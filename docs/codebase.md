# Codebase map

A file-level guide to the repository. Use it to jump straight to the right
package instead of searching. Runtime behaviour is in
[architecture.md](architecture.md); the HTTP contract is in
[contracts/api.md](contracts/api.md).

## Package map

Every top-level folder and package in one line, then the import rules.

```
cmd/delta-agent/           main + serve, host, doctor (+ the checks Settings › Health runs), backup/export/restore/compact, uninstall
internal/config/        TOML load, defaults, validation, XDG paths
internal/model/         domain types; no I/O dependencies
internal/store/         SQLite (single connection), migrations, repositories
internal/herdr/         unix-socket JSON client, reconnect, session bootstrap
internal/termhost/      built-in terminal host: herdr protocol subset, PTYs, screen-rule status
internal/agentbridge/   keeps `codex app-server`, `claude --print` or an ACP agent in a run's pane and serves the server a private socket (stdlib and `acp` only)
internal/runner/        `delta-agent runner`: another machine's host, worktrees and logs for this server
internal/tunnel/        runner connection: upgrade, then HTTP/2 over it (stdlib only)
internal/runnerapi/     the runner's JSON operations and client
internal/runnersys/     the machine operations a runner's launch steps run with (commands, files, users)
internal/agentproc/     an agent's processes from /proc: its private OpenCode server and MCP list
internal/childproc/     a command and all it starts end with its context, and the wait for it is finite (stdlib only)
internal/checkrun/      a check's command on any machine: output tail, process group, the runner's plain run
internal/vt/            terminal emulator behind the host (herdr's text/ANSI reads)
internal/orchestrator/  task lifecycle, queue, context, run/resume, reconcile
internal/agentadapter/  declarative agent adapter specs, presets, status/launch/dialog registries (stdlib only)
internal/acp/           Agent Client Protocol (ACP) message types and session log (stdlib only)
internal/transcript/    Claude/Codex/OpenCode/Antigravity/declarative/ACP log adapters (no terminal fallback)
internal/prompt/        parses TUI dialogs (permissions, questions, plans)
internal/api/           HTTP + SSE + auth + metrics + embedded SPA (dist/)
internal/events/        in-process SSE fan-out
internal/worktree/      git CLI worktree/diff/merge helpers
internal/gitguard/      which repository the host's git works on in a task's folder, and what it may run there
internal/confine/       keeps a git to the folders it may write in (Landlock)
internal/limits/        read-only plan usage for claude/codex/opencode/agy
internal/modelcatalog/  model families and their version order, the stored form of a family (stdlib only)
internal/pricing/       models.dev list prices that put a cost on codex/opencode usage and live claude runs
internal/scratchpad/    conservative Claude session-scratchpad cleanup
internal/artifacts/     delta-agent:artifact block parser + working folder
internal/datafile/      private Agent thread files: content sniffing, CSV/text profile, workbook sheets as CSV, problems (stdlib and model only)
internal/webread/       web research of private Agent turns: reads one public page as text, refuses non-public addresses (stdlib and x/net/html)
internal/textdiff/      bounded line diff (artifact history)
internal/learnings/     delta-agent:learnings block parser
internal/agentsetup/    delta-agent:agents parser (retired: stripped, makes nothing)
internal/agentproposal/ the agents proposed for a project in Agent mode
internal/subtasks/      delta-agent:subtask delegation block parser
internal/issues/        delta-agent:issue proposal block parser (backlog)
internal/issuetracker/  GitHub/GitLab/Linear/Jira Cloud issue clients for the external tracker sync
internal/agentskills/   read-only scan of the CLIs' skill/command folders (slash menu)
internal/projectfs/     os.Root-confined listing/reading of project files (file pane)
internal/secretbox/     AES-256-GCM sealing of connection and secret values
internal/speech/        dictation: WAV checks, silent test audio and one OpenAI-style transcription request with redacted failures (stdlib only)
internal/userauth/      user accounts: roles, password hashes, session and API tokens (stdlib only)
internal/webauthn/      passkeys: relying party, WebAuthn options, registration and assertion checks (stdlib only)
internal/oidc/          single sign-on: OpenID Connect discovery, code exchange, ID token checks (stdlib only)
internal/servetls/      HTTPS Delta Agent serves itself: ACME (autocert) or certificate files
internal/buildid/       a process's own build (executable hash), the host's against the server's
internal/connectors/    catalogue of standard connections and their guided setups
internal/container/     Docker/Podman: find the engine, build the agent image, run options
internal/homefs/        opens paths in a task's home below that home only (stdlib only)
internal/taskhome/      a sandboxed task's home or its agent's, the agents' sign-in folders, the person's instructions and skills
internal/sandbox/       carries out a run's sandbox recipe for server and runner: check, hosts, mounts, the bubblewrap launch
internal/modelstub/     a stand-in for the agents' model APIs, for live tests without an account (stdlib only)
internal/egress/        container gateway: run-token API pass-through and allowlist proxy (stdlib only)
internal/mcp/           MCP client (HTTP, SSE, a program's pipes) and the server side of a sandboxed task's connections (stdlib only)
internal/modules/       catalogue of optional feature modules (simple mode), stdlib only
internal/updates/       release manifest, semantic version and CHANGELOG section helpers, stdlib only
internal/agentcheck/    first-run checks of the agent CLIs: version range, sign-in, stdlib and i18n only
internal/docscheck/     the user documentation's page list, links, anchors and images (make docs)
internal/sampleproject/ the embedded practice repository the sample project is written from, stdlib only
internal/health/        system check types, doctor's printer, plain words for raw errors (stdlib only)
internal/bugreport/     the bug report bundle (delta-agent bug-report, Report a problem) and its redaction
internal/i18n/          text the server words for a person: Define, Msg for the panel (stdlib only)
web/                    React 19 + Vite 7 + TypeScript SPA (Astryx components, plain CSS)
scripts/                server control, smoke, backup, changed Go packages, release, install, the push check (hooks/)
Dockerfile, deploy/     the container image, its entrypoint, compose files (remote setup)
.github/workflows/      tests (ci.yml, macos.yml), releases and the image (release.yml), advisories
                        (dependencies.yml), new agent CLIs (agent-compat.yml)
CHANGELOG.md            each release's changes and upgrade notes (the release notes)
changelog.d/            one file per change not released yet; a release folds them into CHANGELOG.md
docs/                   architecture, codebase, development, contract, plans
```

Backend dependency direction:
`cmd → api → orchestrator → {store, herdr, transcript, scratchpad, worktree, config, events, pricing, connectors, issuetracker, buildid, container, modules, agentcheck, sampleproject}`;
`cmd → termhost → {herdr types, vt, buildid, prompt}` (the orchestrator never imports the host);
`cmd → runner → {runnerapi, runnersys, tunnel, herdr, runtimebackend, worktree, transcript, artifacts, config, projectfs, checkrun, limits, container, egress, agentproc, scratchpad, agentcheck, model}`
and `{api, orchestrator} → {tunnel, runnerapi}` (the server never imports `runner`);
`runnerapi → {tunnel, model, transcript, worktree, projectfs, limits, egress}`; `runnersys → runnerapi`; `limits` is stdlib only;
`{orchestrator, runner} → checkrun → model`;
`{cmd, orchestrator, runner} → taskhome → {container, homefs, model}`; `{transcript, container, runnersys, orchestrator} → homefs`;
`{worktree, orchestrator, skillrepo, pack, gitguard} → childproc` (stdlib only);
`{worktree, container, orchestrator, runner, runnerapi} → gitguard → {childproc, confine}` (`confine`: stdlib and `x/sys` only);
`{orchestrator, runner} → agentproc → herdr` (types only); `tunnel` is stdlib only;
`{agentbridge, transcript, prompt} → acp` (stdlib only);
`transcript → pricing` (stdlib only); `config → modules` (stdlib only);
`agentcheck` imports only `i18n`; `sampleproject` is stdlib only;
`{orchestrator, cmd} → modelcatalog` (stdlib only);
`{cmd, api, orchestrator} → userauth` (stdlib only);
`{api, orchestrator} → webauthn` and `orchestrator → oidc` (both stdlib only);
`{config, orchestrator} → egress` (stdlib only);
`{api, orchestrator} → mcp` (stdlib only);
`{orchestrator, runner} → sandbox → {model, container, egress, artifacts}`;
`{config, orchestrator, cmd, deltaagent root} → updates` (stdlib only);
`cmd → servetls → {config, golang.org/x/crypto/acme}`;
`{cmd, api, orchestrator} → health` (stdlib only): `cmd` implements the
checks and hands them to `api` as `Options.Checks`.
`{cmd, api, orchestrator} → bugreport → {config, health, model}`: `cmd`
collects the environment and hands it to `api` as `Options.Environment`.
`model` is shared and imports only `i18n`; every package may import `i18n`
(stdlib only); `web` talks only HTTP/SSE.

## Backend tree

### `cmd/delta-agent`

| File | Contents |
| --- | --- |
| `main.go` | CLI dispatch; `runServe` (native Windows refusal through `servePlatformMessage`, config, `CheckExposure` refusal, `servetls.New`, store, the first operator token (`prepareSignIn`), runtime client, orchestrator, the plain HTTP server plus the HTTPS and redirect listeners with `[server] tls`, signals; exit status 1 when a listener fails), logger setup, `lockErrorTitle`, usage text |
| `open_browser.go` | The first start's sign-in link in the person's browser: `desktop.opener` (`open`, `xdg-open`, or Windows' PowerShell from WSL; none over SSH, without a terminal or desktop, or from a task's pane), `openSignIn` (once the server answers), `startOpener`; `service install` and `start` use them too |
| `agent_path.go` | `addAgentInstallDirs`: the folders the agents' installers use (`agentcheck.InstallDirs`) last on PATH of `serve` and `doctor`, so an agent installed meanwhile is found |
| `first_sign_in.go` | `prepareSignIn` (whether this start makes an operator token: not with accounts on loopback) over `orchestrator.FirstSignIn`, `announceSignIn` (the one-time link on stderr or as a JSON log line, or the warning of an open install) |
| `token.go` | `delta-agent token url` (`tokenURL`: a one-time link through `orchestrator.MintSignInCode`, refused in a task's shell) and `delta-agent token new`/`rotate [--if-missing] [--current-token-stdin]` (`newToken`, sign-in on): a random operator token, only its SHA-256 written as `[server] token_sha256` (`config.Set`), a locked secrets key relocked first (`secretbox.Relock`, refused without the current token), the token printed once with a `#token=` sign-in link (`signInBase`) |
| `config_cmd.go` | `delta-agent config set|unset|check|show`: `configCommand` for `set` and `unset` (`config.Set`, then a note when the result would fail `CheckExposure`), `runConfigCheck` (text or JSON findings, exit 1 on errors), `runConfigShow` (`--effective` layers `orchestrator.StoredConfigWithOverrides` over the file, reporting provenance and skipped overrides), `configIssuesFor` for doctor, bug reports and Settings › Health |
| `doctor_remote.go` | `remoteAccessCheck` (`security.remote`): this machine only, plain HTTP beyond it, a proxy's HTTPS, or Delta Agent's own (`acmeCheck` reads autocert's cache, `certFileCheck` the `tls_cert` file: expiry, host name); `tailscaleOperatorCheck` (`security.tailscale_operator`, only when it warns): `tailscale debug prefs`' `OperatorUser` is Delta Agent's own account or `[agent_user]`'s |
| `attach.go` | `delta-agent attach [--resize] [TASK]` (`runAttach`): lists the host's workspaces (`listAttachable`) or runs `termhost.Attach` in raw mode (`attachTerminal`); `attachTarget` turns a task id into its workspace label; follows the stored `runtime.backend` override |
| `attach_tty_unix.go`, `attach_tty_other.go` | Raw mode (`makeRaw`, `ttyState.restore`), `isTTY` and `terminalSize` through `golang.org/x/term`, `notifyResize` (SIGWINCH); the stub for other systems |
| `service.go` | `delta-agent service install|uninstall|start|stop|restart|status|logs` (`serviceCLI`, every seam a field so tests stand in the manager, the server and the clock): `install` (one service per config file, `--name` for another; restarts a running server only when the definition changed; `startStopped` refuses to start beside a server that holds the database unless `--replace` stops it, `stopOutside`), `waitUp` (health answers for this database, or the log's tail), `status` (`--json`, exit 0/3/4), `logs` (`tail` of the definition's log, or the journal); `findByConfig` reads the definitions Delta Agent wrote; `databaseLocked` and `databaseLockHolder` find a server outside the service |
| `service_def.go` | The definitions: `serviceDef`, `renderSystemdUnit` (`KillMode=process`, `OOMPolicy=continue`, `Slice=deltaagent.slice`, `TimeoutStopSec` = `serviceStopTimeout`, output appended to the log) and `parseSystemdUnit` with their quoting (`systemdWord`, `splitSystemdWords`), `renderLaunchdPlist` (`AbandonProcessGroup`, `ExitTimeOut`, `KeepAlive` on failure) and `parseLaunchdPlist`; `serviceMarker` marks a file as Delta Agent's; `serviceEnvironment` (the installing shell's `PATH` without task-scope wrappers, locale, XDG); `serviceBinary` (the invoked path when it is this file, never a `go run` build); `systemdVersion` |
| `service_systemd.go`, `service_launchd.go` | `serviceManager` and its two implementations: `systemdUser` (`systemctl --user`, `parseSystemdShow`, linger through `bootStarter`) and `launchdAgent` (`launchctl bootstrap|bootout|kickstart|print` in `gui/<uid>`, `parseLaunchdPrint`, `launchdDisabled`); `execService` runs their commands |
| `doctor_service.go` | `loginServiceCheck` (`server.login_service`: none, running, outside the service, failed, stopped, not at login, binary gone, another binary than doctor's, behind its checkout, no service manager) on `lookupLoginService`, which tests stand in; `checkoutAhead` counts the commits the binary's checkout has that the running version lacks |
| `host.go` | `delta-agent host [serve|status|stop]` (`runHost`, `hostStatus` with the host's start time and a line when it runs another build, `hostStop`); `runtimeClientConfig` delegates to `internal/runtimebackend`; `backendName` |
| `runner.go` | `delta-agent runner` (`runRunner`): flags (`--server`, `--name`, `--token-file`, `--data-dir`, `--backend`, `--herdr-session`); `runnerToken` reads `DELTA_AGENT_RUNNER_TOKEN` or the file and unsets the variable, so the host and agents never inherit it |
| `doctor_host.go` | `checkHostBuild`: warns when the terminal host runs older (or other) code than this binary, how many agents stopping it ends, and whether the server can replace it on its own |
| `runtime_config.go` | `effectiveRuntimeConfig`: layers the stored `runtime.backend` override over config.toml for attach; `effectiveConfig`: every stored setting on top of it, for doctor (`orchestrator.StoredConfig`, a setting that no longer applies is skipped and named). Both open the database read-only |
| `doctor.go` | `delta-agent doctor` for either backend, on the server's effective configuration (`effectiveConfig`): prints `runChecks` through a `health.Printer`, the counts and the verdict (`Ready`, or `Not ready` with each failing check and its fix), exit 1 on any failure, an unusable config.toml included (`configCheck`); optional `--e2e` real-agent check (starts the built-in host when it is down); `--mask-messages` is the older spelling of `secrets scrub`, and `--token-stdin` or `--user NAME` passes it the operator token or an admin's password; `checkForgeCLIs`/`checkAzureCLI` (gh, glab, az: installed, signed in, the az extension) |
| `bugreport.go` | `delta-agent bug-report` (`runBugReport`: `--task`, `--messages`, `--lines`, `--out`, `--title`): `collectBugReport` reads config.toml (a file that fails to load goes in raw, with only the config check), the effective configuration, every check (`runChecks`, Full), the database read-only (Settings' override names, project folders, the task through `bugreport.ReadTask`) and the log files, so it works with the server down; `bugReportEnvironment` (also the server's `api.Options.Environment`: build, runtime version, isolation, `agentVersions` against `agentcheck`), `bugReportDone` (what the zip holds, then the prefilled issue form or the text to paste) |
| `doctor_checks.go` | The checks doctor and Settings › Health share: `checkEnv` (config, live runtime client, server mode, secrets status, config check findings), `runChecks` (sections in order for the CLI; in parallel, replayed in order, in the server), `reportFacts`, `checkRuntime` (socket, ping, protocol, session, host build, Claude manifest), `checkAgents` (installed; the CLIs on PATH even when none is enabled, `installedAgents`; `noAgentsCheck`, and `agents.signed_in` when `needsSignIn` holds for every usable agent; `agentVersionCheck` against `agentcheck`'s verified range; `agentSignInCheck`, which asks the CLI through `agentcheck` as the setup wizard does, or reads the agent user's home files), `checkTools`/`checkGit` (2.39+), `checkStorage` (data dir writable, disk free, schema, state-dir modes), `checkSecurity` (`authCheck`, `secretsKeyCheck`, `taskScopeCheck`, agent isolation), `checkServer` (operating system, listen addresses, embedded UI, `configKeysCheck`: unknown/deprecated/invalid keys from `config.Check` with line and accepted values), `logFiles`; every finding a `health.Check` with its plain explanation and fix, `Fail` only for what keeps a first task from running |
| `doctor_voice.go` | `checkVoice` (doctor only, not Settings › Health): sends one second of silence to the dictation endpoint through `TestVoiceOffline` and warns when it cannot be reached or refuses; offline mode skips a hosted one |
| `doctor_instructions.go` | `checkAgentInstructions` (`agents.instructions`): each stored project's `AGENTS.md` (`storedProjects`; a project without one or whose folder is on a runner is left out) measured by `measureFile`; one OK line for the files within 16 KiB and 300 lines, a warning per larger file with the section-size `awk` command as its fix, and above 32 KiB (Codex's default `project_doc_max_bytes`) an explanation that Codex never reads the rest |
| `doctor_install.go` | The machine's checks: `osCheck` (the server does not run on Windows), `linuxOnlyCheck` (one note on the protections macOS lacks), `checkListeners` (`tryListen` on each `[server]` address; `platformDatabase` asks a taken one whether it is this Delta Agent, `platformHealth` its pid too), `gitIdentityCheck` (`git var GIT_COMMITTER_IDENT`), `sandboxToolsCheck` (`bwrap`, `socat`), `installCommand` (this machine's package manager), `configCheck`; `hostOS` and `hostSupported` are variables so tests stand in another system |
| `scratchpad.go` | `delta-agent scratchpad-clean`: internal, run as the agent user; one `scratchpad.RemoteRequest` on stdin, one `RemoteResult` on stdout |
| `secrets.go` | `delta-agent secrets status` and `delta-agent secrets relock` (current and new operator token on stdin, never argv; `secretbox.Relock`; with `--user NAME` the first line is that admin's password, `orchestrator.RelockKeyAsAdmin`); `readOfflineKey`/`readAdminPassword` (token or admin's password from stdin, without echo on a terminal) |
| `private_memory_linux.go`, `private_memory_other.go` | `keepMemoryPrivate`: `PR_SET_DUMPABLE` 0 so a same-user agent cannot ptrace the server or read its memory |
| `doctor_isolation.go` | `checkAgentIsolation`: state-dir modes, the agent user's sudo rule and home view, and a probe run as the agent (or the server's user) for root routes (groups, passwordless sudo, docker/Docker Desktop sockets, WSL interop, writable Windows drives) and server-state exposure; `isolationFindings` turns the probe's output into worded findings (`rootGroups` and each target's risk are messages; a path risk names its first path, `msgRiskPaths`), `isolationChecks` reports them (the ways to root one per line, exposures in one sentence, both `i18n.List`) |
| `container_signin.go` | `delta-agent container login AGENT --sandbox [--account NAME] [--data-dir DIR]` (`sandboxLogin`: a home made for the sign-in alone, `taskhome.NewLogin`; `agentHomeLogin`: in the home the agent's tasks share, only in a container or bubblewrap) and doctor's `container.<agent>.sandbox_signed_in` check (`checkSandboxSignIns`) |
| `doctor_container.go` | `checkContainer` (with `[container]` on, instead of the host-user probe): engine and its user mode, network, image, container home and per-agent sign-ins (`container.SignedIn`), `checkContainerAgentName` (the engine through a link named `claude` reads `claude` in `/proc/<pid>/comm`, Linux), `checkContainerIsolation` (the isolation probe run inside a home-only container: home files, `~/.ssh`, state, engine sockets; one finding per risk, `containerIsolationChecks`), `checkContainerSandbox` (`container.SandboxProbe` in a container with the nested-sandbox options; `sandboxCheck`), `checkContainerGateway`; `containerCheck` and `probeFailed` build every container finding from its title and summary messages, so each reaches Settings › Health worded and prints doctor's line |
| `users.go` | `delta-agent user list|add|passwd|role|disable|enable|remove` (`runUser`): works on the database directly whether the server runs or not (`userCLI`); a password from stdin, asked twice with echo off on a terminal; timeline events with `"via": "cli"`; `splitUserArgs`; `add` and `role` take `--projects`/`--all-projects` (`projectFlags`, checked by the orchestrator's `NewAccountProjects`/`ChangeAccountProjects`); `add` and `passwd` open the account's 24 h recovery window (`recoveryNotice`) |
| `agent_logins.go` | `heldAgentLogins` (accounts per agent kind Delta Agent holds a sign-in for, read from the database read-only), `containerSignInCheck` (doctor's `container.<agent>.signed_in` check: the held sign-in, the container home's, or a warning whose fix names Settings › Subscriptions for Claude), `withHeldSignIns` (softens the host or agent-user sign-in check when Delta Agent holds sign-ins for the agent), `claudeTokenChecks` (doctor: accounts with a stored setup token and the day it goes), `claudeAccountRef` (an account's name or id for `login --account`) |
| `doctor_gateway.go` | `containerNetworkChecks` (what `full`/`allowlist`/`host` reach on the engine; `full` warns when a container reaches Delta Agent's own listener without a token; `allow` ignored off `allowlist`), `checkContainerGateway` (an `egress.Gateway` in the doctor process with a stand-in API on a temporary socket, or on the relay transport on `127.0.0.1` behind `startDoctorRelay`'s relay container and volume, `gatewayProbeScript` run through `container.RelayArgv` in a container on the configured network), `gatewayFindings` (API with and without a run token; on `allowlist` an allowed host, a host off the list, loopback, a direct connection, DNS), `gatewayVia` (how the relay brings the gateway into the container, a message nested in the findings) |
| `container.go` | `delta-agent container build [--pull] [--project P]`, `login [AGENT]` and `shell [--project P]` (`runContainer`): build or pull the image (a project's: `container.EnsureImage` with `Force`), run an agent's sign-in or a shell in a container with only the container home (host network on Linux so localhost sign-in callbacks work); `homeContainerSpec`, `containerRunOutput`/`containerRunOutputWith` (optionally with the nested-sandbox options) for doctor |
| `container_project.go` | Project images from the command line: `storedProjects` (read-only database), `findProject` (id, name or folder), `projectPlan`, `describePlan` (a message; `describePlanText` for the command line), `describeFeature`, `buildOptions` (context copies under the data dir, state protected, `cliRegistryLogins` for private features), `checkProjectImages` (doctor: each project in its own image with its status, `projectImageCheck`, its installed features, `projectFeatureCheck`, and devcontainer notes, each worded by its own message; the rest counted) |
| `doctor_sudopty.go` | `checkSudoPty`/`sudoUsesPty`: reads `sudo -n -l` and `sudo -V` and warns when `use_pty` applies to the agent user (herdr would see only `sudo` and never detect the agent) |
| `doctor_signin.go` | `checkSignIns` (`tools.git_sign_in*`): asks Git's credential helpers for the sign-in to each HTTPS host of the stored projects at the same time (`worktree.SignIn.Ask`), a warning per host that does not answer in time and one line each for those that have a sign-in or none; also on the server's scheduled runs |
| `doctor_shell.go` | `checkClaudeShellWrapper`: notes when `claude` is a function or alias in the user's interactive `$SHELL` (bash, zsh, fish), which can drop the task's `CLAUDE_CONFIG_DIR` |
| `doctor_manifest.go` | `checkClaudeManifest`: warns when a local herdr Claude rules override is behind herdr's downloaded rules, or when those rules detect the external-imports question themselves |
| `scrub.go` | `delta-agent secrets scrub [--dry-run] [--token-stdin \| --user NAME]` (and `doctor --mask-messages`): runs `orchestrator.ScrubStoredTextOffline` and prints counts per table and project, never values; takes no backup; `lockedKeyAdvice` says what opens a locked key |
| `fix_usage.go` | `delta-agent doctor --fix-usage [--dry-run]`: prints the Claude usage recount (priced where no exit record covers a call), the Codex/OpenCode pricing backfill and the context count of ended Claude/Codex/OpenCode runs without figures (`printContextPlan`), backs the database up as `.db.zst`, then writes all three |
| `backup.go` | `delta-agent backup` (compressed copy without migrating: `.db.zst` by default, legacy gzip for a `.gz` output, raw for other explicit `--out`; prunes older manual backups beyond `[storage] manual_backups`) and `delta-agent export`; `storeOptions` (backup dir and `[storage] migration_backups` for every CLI open) |
| `restore.go` | `delta-agent restore [FILE] [--check] [--force] [--user NAME]`: lists backups, takes the database lock (refuses while a server holds it, naming its pid), runs `store.Restore`, says whether `secrets.key` opens the backup's sealed values (a locked key only with `--user`: `restoreKey` opens it with that admin's slot before anything changes); `schemaStatus` for `delta-agent doctor` |
| `db.go` | `delta-agent db compact`: takes the database lock (refuses while a server holds it, naming its pid), runs `store.Compact`, reports the sizes before and after and where the old database is kept |
| `agent_user.go` | `delta-agent agent-user setup\|remove` (`runAgentUser`, Linux, refuses root): `agentUserScriptArgs` reads the configuration as the operator, `agentUserSudoArgs` runs the embedded `scripts/agent-user-setup.sh` (`deltaagent.AgentUserScript`, root `agentuser.go`) as `sudo -- bash -c`; a removal with `--agent` and `--view` needs no configuration, since uninstall has removed it |
| `uninstall.go` | `delta-agent uninstall [--keep-data] [--yes] [--config PATH]` (`uninstallCLI`, every seam a field): `buildPlan` inventories Delta Agent state without changing it — service definitions, live-task refusal, scopes, worktrees/branches, runtime and data targets — and `apply` removes it in order (services, `stopServer` for a server outside them that `runningServer` finds, terminal host stop, systemd scopes/slices, ACL strip, artifacts, worktrees, runtime, data, config); `printManualSteps` names the herdr session and `delta-agent agent-user remove` commands, the program's own removal last; `safeRemoveTreeRoot`/`safeRemoveFile`/`protectedMountAt` skip mounted paths and configured agent-home views; custom backup dirs outside the data dir remove only backup files |
| `client.go` | Shared HTTP API client (`platformClient`, `apiError`, `serverBaseURL`, `applyOfflinePolicy`, `matchProject`, `resolveProjectRef`), lazy-refreshing local session minter (`sessionMinter`), `cli.json` state (`loadCLIState`/`saveCLIState`), `dialogAnswerBody`, `issueCreatePayload`, and `apiCLI.connect` (`compat.Identity`) |
| `cli.go` | `delta-agent task new\|list\|show\|reply\|approve\|stop\|done`, `delta-agent issue new\|list`, `delta-agent project list\|use`: scriptable HTTP CLI with `--json`, interspersed flags, stdin/file input and project scope |
| `mcp.go` | `delta-agent mcp`: newline-delimited stdio JSON-RPC 2.0 MCP server (`mcpServer`, 16 MiB line bound) exposing task, issue, project and artifact tools plus `platform://artifacts/{id}` resources through the same HTTP API auth and human gates |
| `pause.go` | `delta-agent pause [status]`, `delta-agent resume` and `delta-agent stop-all` (`pauseCLI`): HTTP calls to the running server's pause routes via `client.go`, the stop-all preview and confirmation (`--yes` without a terminal) |
| `update.go` | `delta-agent update [--check] [--version] [--from] [--manifest] [--config] [--dir]` (`runUpdate`/`updateCommand`): reads config and stored overrides for offline and `[updates] url`, loads the manifest (local path or URL, refused offline over HTTP), compares semver, detects an install-script install by the sibling `.delta-agent.sha256` stamp (Homebrew and `go install` get the command to run instead), takes a version named with `--version` from its own release while no stable one exists, resolves the installer (local `--from`, `manifest.install_url`, local `scripts/install.sh`), runs `sh install.sh --version <target> --dir <dir> [--from]` and prints the restart and terminal-host notes |
| `main.go` | `runServe`: native Windows refusal via `servePlatformMessage`, `instancelock.AcquireDatabase`, open the store, `orchestrator.StoredRuntimeConfig` for the backend Settings last chose, then `AcquireRuntime`; logs `another instance is running` only for `ErrLocked` (`lockErrorTitle`); passes the lock set and initial client to the orchestrator |
| `sys_unix.go`, `sys_other.go` | `terminate` (SIGTERM), `processAlive`, `sameDevice` and `isMountPoint` (different device from parent); the non-Unix stub keeps the binary building |
| `doctor_test.go`, `doctor_checks_test.go`, `doctor_install_test.go`, `doctor_manifest_test.go`, `fix_usage_test.go`, `log_test.go`, `host_test.go` | CLI/logger unit tests; runtime client configuration per backend; auth exposure, agent sign-in and git version checks |
| `stop_script_test.go` | `TestServerScriptOutwaitsShutdown`: `scripts/server.sh`'s `STOP_TIMEOUT_DEFAULT` stays at or above `orchestrator.ShutdownGrace`, so `stop` never SIGKILLs a server mid-drain |
| `server_script_test.go` | `scripts/server.sh` with a stand-in `delta-agent` and `make`: `restart --build` reaches the login service or fails before it builds or stops anything; `status` flags a service on another binary |
| `version.go` | `version`, the semver the binary reports (`-X main.version=…` from `scripts/version.sh` or a release tag); `resolveVersion` falls back to the module version Go stamped, then `0.0.0-dev+g<commit>` |
| `docs_checks_test.go` | `scripts/docs-only.sh`, which decides whether CI runs only `make verify-docs`: what counts as documentation, code moved into `docs/`, a base git cannot find; and every test in the `Makefile`'s `DOCS_TESTS` exists in the packages it runs |
| `release_scripts_test.go` | Offline runs of the release scripts from temporary copies: `scripts/version.sh` on tags, pre-releases and changes; `scripts/install.sh --from` (install, upgrade, a version the folder does not hold, a tampered archive, a binary reporting another version, the unfilled copy, the folder added to PATH in each shell's startup file) and from a server laid out like GitHub releases (latest, named pre-release, signature); `scripts/release.sh` `notes`, `build`, `publish` and `tap` with stubs of `gh` and `cosign`; `scripts/verify-publication.sh`; the tags of `scripts/publish-image.sh`; `scripts/hooks/pre-push` (private text, a private address, an unrelated history); `scripts/check-private.sh` (new and tracked files, paths, no text in the output, no deny file) |

### `internal/instancelock`

| File | Contents |
| --- | --- |
| `instancelock.go` | `Acquire` (exclusive flocks on `<db>.lock` and the herdr session or `<host socket>.server.lock`), `Locks.Release`, `PrepareRuntime`/`RuntimeChange.Commit`/`Abort` so a live backend switch takes the new runtime's lock before releasing the old one, `HerdrSessionLockPath`, `ErrPlatformUnsupported` and `noFlockError` (native Windows names WSL 2 or the container image) |
| `flock_unix.go`, `flock_other.go` | `flockExclusive`; the non-Unix stub fails closed with `noFlockError` |

### `internal/runtimebackend`

| File | Contents |
| --- | --- |
| `runtime.go` | `ClientConfig` (`[runtime]` → `herdr.Config` for herdr or the built-in host, including binary, `ServerArgs`, socket, log and systemd scope), `Name`/`DisplayName`, `ErrUnsupported`; shared by `delta-agent serve`, `doctor` and the orchestrator's live switch |

### `internal/buildid`

| File | Contents |
| --- | --- |
| `buildid.go` | `Info` (version, `ID` = SHA-256 prefix of the executable, `Built` = its mtime, `Started`), `Self` (reads `/proc/self/exe`, which still opens a replaced binary), `CapabilityKey` and `FromCapabilities` (the build in a host's `ping`), `Compare` → `Current`/`Older`/`Other`; a host that reports no build is `Older`. Stdlib only |

### `internal/config`

| File | Contents |
| --- | --- |
| Configuration schema, default file, generated reference, `config check` and `config show` | `internal/config/schema_fields.go` (all section and key metadata: description, default, accepted values, live/restart mode, deprecated/secret flags and default-file comments), `internal/config/schema.go` (`FieldDef`/`SectionDef`, the reflection tree validated by `TestSchemaCoversConfig`, `RestartSettings` derivation and `renderDefaultFile`), `config.go` (`Config`, `Defaults`, `finalize`, `writeDefault`), `check.go` (`Check`: unknown keys with suggestions, deprecated keys and invalid values with line numbers and accepted values; annotated load errors), `show.go` (`Presence`, `ShowData`, text and JSON rendering with sources, override provenance and secret redaction), `reference.go` (`ReferenceMarkdown`, checked by `TestConfigurationReference`); `make config-docs` writes `docs/configuration.md` |
| `config.go` | All TOML sections, `Defaults`, `Load`, `finalize` (validation/defaults); `[container]` (`ContainerConfig`, `finalizeContainer`, `ContainerNetworkFull`/`Host`, exclusive with `[agent_user]`), `AgentReadHome` (agent user view, container home or ""), `SizeBytes`; `[modules]` (`ModulesConfig`: nil `Enabled` = every module, a fresh config file lists them all); `[runtime]` (`RuntimeConfig`, `BackendHerdr`/`BackendDirect`, `HostSession`, `Config.RuntimeSession`, `finalizeRuntime`), `[server]` remote access (`PublicURL`, `TLS` (`TLSACME`/`TLSFiles`), `HTTPSAddr`, `HTTPAddr`, the ACME and certificate keys, `finalizeServerAccess`, `AuthConfigured`, `Listeners`, `CheckExposure`/`ErrExposedWithoutAuth`, `ListensBeyondLoopback`), `Expand`, `Dir`, `DataDir`, `DefaultPath`, `writeDefault` (schema-driven); webhook destinations (`WebhookDestination` with `WantsProject`/`DigestInterval`, `WebhookDestinations` with the legacy `webhook_url` as `default`, `WebhookFormatNames`, `ValidateWebhookURL`, `RedactWebhookURL`); `[storage]` backup schedule defaults |
| `backup.go` | `[storage] backup_time`, `daily_backups` and `weekly_backups`: defaults, `NormalizeBackupTime`/`ParseBackupTime`, `ScheduledBackupsEnabled`, `NextBackupAt` |
| `auth.go` | `[auth]`: `AuthConfig` (`Require`: `RequireAny`/`RequireStrong`), `OIDCConfig` (issuer, client id, label, scopes, allowed domains and groups, groups claim, `accounts` link/create, `default_role` viewer/operator; a `client_secret` key in the file is refused: the secret is sealed in the database), `NormalizeOIDC`, `NormalizeRequire`, `finalizeAuth` |
| `edit.go` | `Set`/`Edit`: changes config.toml in place by line (`editTable`: replaces a key, uncomments a `# key =` line, or appends to its table, keeping comments and the file mode), resolving `TABLE.KEY` through the struct's toml tags (`settingField`, plain values only), then refuses unless the result parses, says what was set and `Load`s; `delta-agent config set` and `token new` use it |
| `notify.go` | Notification routing and formats: `QuietHours` (`QuietUntil`, `Location`, `NormalizeQuietHours`), `DesktopRouting` (`[notifications.desktop]`: projects, `ignore_quiet_hours`), `NormalizeDigest`/`DigestInterval`, `NormalizeProjects`/`ProjectsInclude`, `NormalizePublicURL`, `ValidateDestinationURL` (per format), `NtfyTopic`, `EmailTarget`/`ParseEmailURL` |
| `overrides.go` | Live settings layer: setting keys (`Key*`, `ScalarSettingKeys`, `StringSettingKeys`, `ListSettingKeys`, `RestartSettings`, `WebhookSettingKey`), `Overrides` (per-key JSON `Encode`/`Decode`, `Has`, `Clear`, `Keys`), `WebhookOverride` (replace/add/tombstone), `Overrides.Apply` (file + overrides → validated `Config`), `Config.Clone`; `modules.enabled` (`validateModules`, `SameModules`) |
| `config_test.go`, `schema_test.go`, `check_test.go`, `show_test.go`, `overrides_test.go`, `modules_test.go`, `notify_test.go` | Load/validation/round-trip tests; schema completeness, restart order, default-file and reference drift; `config check` findings and annotated errors; `config show` sources, provenance and redaction; override precedence, validation and webhook replace/hide/add; quiet hours, digests and destination URLs |
| `main_test.go`, `installation_test.go` | `TestMain` pins `HOME`, `XDG_CONFIG_HOME` and `XDG_DATA_HOME` to an empty home and clears the `CONFIG`/`DATA_DIR` overrides, so no test sees the host's own installation, and fails the run when a test writes into it; `installationHome` gives a test that creates an installation its own. Installation selection, ambiguous state and explicit precedence |

### `internal/model`

| File | Contents |
| --- | --- |
| `model.go` | `TaskStatus` and transitions, `Task`, `TaskView`, `Run`, `Message`, `Dialog`, dashboard types, project/profile/skill/memory/rubric/learning/artifact/schedule/template/agent-setup types, `AgentDescriptor` |
| `issue.go` | `IssueStatus` (`Valid`, `Closed`), priorities and their queue rank, `Issue`, `IssueDetail`, `IssueRef`, `IssueTaskSummary`, `IssueView`, `IssueSettings`, `IssueExternal`, `IssueTracker`, `IssueTrackerSync` |
| `webhook.go` | `WebhookDeliveryState` (`pending`/`delivered`/`failed`), `WebhookDelivery` |
| `notify.go` | `PushDevice` (endpoint and keys; never serialised; `UserID`, its owner), `PushKey`, `NotificationHold` and its reasons (`HoldQuietHours`, `HoldDigest`), `HeldChannel`; each person's `NotifyPrefs` (`NotifyTasksMine`/`Unowned`/`All`) and `TaskWatch` |
| `pause.go` | `Pause` (global when `ProjectID` is empty; `Source` ui/cli/api), `PauseState` |
| `thread.go` | Private Agent threads, ordered messages and turn states |
| `thread_file.go` | `AgentFile` (a thread's CSV or text file without content), `FileProfile`, `FileColumn`, `FileProblem`, `FileSheet`, `FilePreview` |
| `agent_action.go` | `AgentAction` (a change an Agent turn made or proposes, its states and approval reasons), `Autonomy` (ask, manage, autopilot), `BuiltinAgent`, `AgentTaskRef` and `TaskStarter` (the thread a task came from, for its person only) |
| `request_advice.go` | `RequestAdvice` (what an agent recommends for one permission request, and how that stands) |
| `agent_limit.go` | `AgentLimits` (what a person set), `AgentLimitValues` and `DefaultAgentLimits` (what holds on a level), `AgentActivity` |
| `task_question.go` | `TaskQuestion` (`task.question`: the question, what was read, who has the conversation, how it ended: the `QuestionHeld…` reasons) and `Task.IsQuestion` |
| `agent_finish.go` | `AgentFinish` (that an agent finished a task by itself, or the condition it was refused on: the `Finish…` reasons), `TreeClean` and the other states of a checked folder, `BranchProtected` (names and `*` patterns) |
| `merge_follow.go` | `MergeFollow` (`task.merge_follow`: the merge of a task's request, whether a person keeps the task open, the `MergeHeld…` reason it stays in review), `TaskMerge`, `MergedTasks` (the preview of the setting) |
| `agent_plan.go` | `AgentPlan` (a plan a thread's agent drafted: states, whether its work starts), `PlanProject`, `PlanIssue`, `PlanItem` and `PlanWait` with its `PlanWait…` and `PlanHold…` reasons |
| `agent_note.go` | `AgentNote` (what an agent of Agent mode remembers for one person), `AgentNotes` (their list with one agent), `NotesUsed`, `LostNotes` |
| `thread_agent.go` | `ThreadAgent`, a person's own agent in Agent mode, as the person asking has it, `Allows` (its linked projects) and `AgentOff` (why a thread's agent is out of reach) |
| `chat_choice.go` | `ChatChoice` (what a thread or an agent chose to run on: kind, account, model, effort) and `ChatRun` (what a reply or a report ran on) |
| `thread_agent_group.go` | `ThreadAgentGroup`, a named group a person made for those agents |
| `thread_agent_setup.go` | `ThreadAgentSetup`: a person's answers for a project, the agents proposed (`ProposedAgent`), the ones made and the job |
| `model_preference.go` | `ModelPreferences` (a person's orders and blocks in one `PreferenceScope`: everywhere, a project or an agent of Agent mode) |
| `task_choice.go` | `TaskChoice` (what Delta Agent chose for a task, why and on which figures), the difficulties and the headroom levels |
| `thread_sources.go` | Work sources: a thread's selected projects and range, what a turn read, access states and drop reasons |
| `thread_report.go` | Private reports: `AgentReport`, `ReportJob` (generate or refine, its draft and failure), `ReportSection` and the five section keys, `ReportRevision` (edited, refined, restored, generated), `ReportContent`, `ReportBasis` (turns, range, files as sent, Work source records), `AgentReportView` |
| `thread_schedule.go` | A thread's schedules: `AgentSchedule`, `AgentScheduleRun`, `TurnSchedule` (what marks a scheduled turn), the skip reasons and which of them count as failures (`AgentSkipCounts`), `AgentScheduleMaxFailures` |
| `user.go` | `User` (`Name`, `Disabled`), `PersonRef` (an account by name), `UserToken`, `UserSession`; `Actor`, `ActorOperator`, `WithActor`/`ActorFrom`/`WithoutActor`: the person behind a request, which the store stamps on events and messages; `User.Email`, `RecoveryUntil`/`InRecovery`, the `Passkeys`/`Identities` counts, `UserSession.Method` and the `SignIn*` method names, `Passkey`, `UserIdentity` |
| `agent_login.go` | `AgentLogin` (an agent account, the method Delta Agent holds for it, `Locked`/`Unreadable`, never the value) and `AgentLoginRuntime` (per runtime: active, source `delta-agent` or `files`, signed in, where), the method/runtime/source constants |
| `agent_account.go` | `AgentAccount`: an account a task can pick (kind, account id, label, enabled `AgentKinds`, `DefaultAgentKind`, `DefaultModel` and `DefaultEffort`) |
| `connection_tool.go` | `ToolSetting`, `ConnectionTool` (a tool in one project; its words are the MCP server's) |
| `sandbox_move.go` | `SandboxPlan`, `SandboxChange` with its effect codes, `SandboxMove` (the record), `HostNote`, `Project.SandboxState`, `Run.SandboxState`, `SandboxStateOf` (the names of older records) |
| `connection.go` | `ShareScope` (`all`/`projects`, `Reaches`), `Connection` (kind, transport, scope and projects, `Env`/`Headers` never serialised), `Secret` (project or `Shared`, scope and projects, `Value` never serialised), `SecretRequest` and its statuses, `SecretAccess`, `RegistryLogin` (registry, username, scope and projects; no password field) |
| `model_test.go` | Predicate tests |

`model` imports no other internal package.

### `internal/store`

| File | Contents |
| --- | --- |
| `store.go` | `Open`, `OpenContext` (no fixed timeout; `WithBackupDir`, `WithMigrationBackups`, `WithLogger` for the pre-migration copy), `openDB` (connection settings, max one, no migrations, no copies), schema hooks, `Fresh()` (true only when the opened database had no applied migrations), `ErrNotFound` |
| `readonly.go` | `OpenReadOnly`: a read-only connection without migrations for CLI readers (`delta-agent doctor`, `delta-agent attach`); extracts a compressed backup (`.db.zst` or older `.db.gz`) to a temporary file that `Close` removes; a missing file is an error and writes fail in SQLite |
| `migrate.go` | Numbered migration runner (`migrate`, `migrateTo` a target version for upgrade tests); `migrations/*.sql`, each followed in its transaction by its Go step in `migrationSteps` when it has one. Refuses a database newer than the build (`SchemaTooNewError`, naming the copy to restore) and copies an existing database before migrating it (`backupBeforeMigrate`); `SchemaVersion` is the build's newest migration |
| `backfill.go` | One-time data-backfill markers and scan progress (`data_backfill`, migration 0075; `data_backfill_progress`, migration 0078): `BackfillDone`, `MarkBackfillDone` (also drops the cursor), `BackfillCursor`, `SaveBackfillCursor`, `BackfillNeedsMerge`, `MarkBackfillNeedsMerge` |
| `backups.go` | Backup file names (`BackupFileName`, `MigrationBackupName`, kinds including daily/weekly, `.db.zst`, legacy `.db.gz` and `.db`), pre-migration, manual and scheduled pruning (`pruneMigrationBackups`, `PruneManualBackups`, `PruneScheduledBackups` keep the newest N, never other files), `ListBackups` (archive header for schema, no decompression), `LatestBackupTime`, `FileSchemaVersion`, `OpenReadOnlyBackup`, `BackupFile` (copy without migrating) |
| `backup_format.go` | Compressed archive format (`PLTBAK01` magic + JSON header + zstd frame), `BackupCompressed`/`BackupCompressedAside` (`openAside`)/`BackupFileCompressed` (VACUUM INTO, `stripSearchIndexFile`, VACUUM, compress atomically), `CopyBackupFile`, `materializeBackup`/`extractBackupArchive`, `readBackupArchiveHeader`, `BackupArchiveExt` |
| `compress.go` | Legacy gzip backup helpers: `readGzipHeader` (schema comment), `compressFile`, `decompressBackup`, `tempCopyFor` (hidden temporary copy that `Store.Close` removes) |
| `search_rebuild.go` | `ensureSearchIndex` (rebuilds when a search table's `_docsize` is empty while its source rows exist)/`RebuildSearchIndex` (repopulates `task_fts`, `message_fts` with FTS5's `'rebuild'`, or with its own copy on a schema before 0077, `library_fts` from skills/memories/artifacts), `stripSearchIndex` (drops each FTS table and recreates it from the copy's own `sqlite_master` statement, then VACUUMs) |
| `message_search_migrate.go` | `fillMessageSearch`, migration 0077's step: indexes every message in the new external-content `message_fts` in rowid batches inside the migration's transaction, logging progress about every 10 s and the free bytes the dropped copy left |
| `restore.go` | `CheckBackup` (read-only: schema, `quick_check`, sealed value count, live runs; handles raw and compressed copies), `Restore` (refuses runs live now but not in the backup unless forced, copies the replaced database aside compressed, stages the copy next to the database, rebuilds an omitted search index, drops the old `-wal`/`-shm`, renames) |
| `compact.go` | `Usage` (`page_size`, `page_count`, `freelist_count` for Settings › Data's free figure), `Compact` (checkpoints the WAL, `VACUUM INTO` a copy beside the database, checks `integrity_check` and every FTS5 table's `integrity-check` (rank 1, which also checks `message_fts` against `message`), hard-links the old file to `<db>.pre-compact`, renames the copy in), `RemoveCompactPrevious` (next successful start) |
| `repo.go` | Remembered repositories |
| `task.go` | Task CRUD, filters, queue/dependency queries, `SetTaskUsageLimited` (monotonic set refused on `done`, clear always), `TaskIDs` (every id, for the wrapper folder sweep) |
| `run.go` | Run CRUD, usage, context figures (`SetRunContext`, the `context_*` columns), prompt-delivery marker, activity, narrow `SetRunBaseTree`/`SetRunPRURL`/`SetRunPRURLIfEmpty`, `EndedRuns` (per agent kind, attempt order), `ListPullRequestRuns` (runs that recorded a `pr_url`), `ListStartTargetTasks` (queued or starting tasks that will continue an existing branch or worktree on a machine) |
| `message.go` | Message sequencing, dedupe (`InsertMessage` reports whether the row is new; `MessageBySource` finds the stored one), pagination, `TaskToolInputs` (file-tool inputs for diff attribution), `ReplaceTerminalCapture`. `message_fts` follows every insert, rewrite and delete of a message through its triggers (migration 0077) |
| `trim.go` | The tool output trim's queries: `TrimTasks` (finished before a cutoff, not marked since their finish), `TrimOutputs` (a task's untrimmed tool results over a size, by `octet_length`, which reads no content), `TrimRewrite` (one transaction: re-checks the task, cuts the rows with the caller's `TrimCut`; the `message_fts` update trigger refreshes their search rows with FTS5's ordinary delete), `MarkOutputTrimmed`, and `MergeMessageSearch`, one bounded FTS5 `merge` step that reports whether it did work |
| `scrub.go` | The secret scrub's tables (`ScrubTables`, `ScrubColumns`: messages, artifacts and revisions, issues with their snapshot and held hashes, comments, memories, learnings, check runs, webhook deliveries, events); `ScrubPage` pages a table by rowid with each row's project and task, optionally only some projects' rows over a bounded rowid window (`ScrubQuery`, `ScrubBatch`); `ScrubRewrite` writes rows back in place, only while they still hold what was read, with `secure_delete` on for its transaction (`withSecureDelete`), and has `message_fts`/`library_fts` (their triggers, or `reindexArtifacts`) refresh the search rows with FTS5's `secure-delete` on for that transaction only (`secureSearchDeletes`), so no merge is needed; `ScrubRewriteOrdinary` does the same with FTS5's ordinary delete, leaving the replaced terms for `MergeMessageSearch` (the space-reclaiming image cleanup uses it); `ScrubSearched` says which tables' rewrites are costly; `ScrubCheckpoint` truncates the WAL (`wipeLog`) |
| `erase.go` | Erasing text from the file: `withSecureDelete` (one transaction with `secure_delete` on, on the store's connection held from setting it to putting it back), `erase` (that plus `zeroUnusedSpace`, which clears the gap and free-block bodies of every b-tree page of `privateTables` through `sqlite_dbpage` (`clearPage`), then `wipeLog`), `wipeLog`/`checkpointLog` (`TRUNCATE` checkpoint; erasures counted against complete checkpoints, deferred while `openAside` holds a backup's read-only connection, run at its close) |
| `event.go` | Timeline events; `insertEvent` (every event insert, settings and pause included) stamps `actor_id`/`actor_name` from the context's `model.Actor` |
| `thread.go` | Migrations 0087–0088, 0097 and 0100 (web research), owner checks, private search, idempotent turns, the partial reply a stopped turn keeps and the thread timeline; `privateTables`; every write through `withSecureDelete` (`changeThread`, `writeThread`), `DeleteThread` through `erase` |
| `thread_file.go` | Migration 0092: a thread's files (`agent_file`, cascading from the thread): `AddThreadFile` (limit, free name, `file.added`), `ListThreadFiles`, `ThreadFileContents` (for a turn), `GetThreadFile`, `DeleteThreadFile` (`file.removed`, through `erase`), all owner-checked; `agent_file` is in `privateTables` |
| `thread_proposal.go` | Migration 0089: the private proposal-to-issue mapping, written with the issue in one `withSecureDelete` transaction |
| `thread_proposal_status.go` | `ListThreadProposals` (the owner's newest filed keys up to a cap, oldest first, marking those whose key names a deleted report), `ProposalTargets` (their projects and issues in one query each, dismissed when the last triage decision was a dismissal) |
| `agent_action.go` | Migration 0103: what Agent turns changed or propose (`agent_action`; `AddAgentAction` finds a repeated one, `MoveAgentAction` changes state only from the expected one), turns that rest on pages or files (`agent_untrusted_turn`) and the General agent's level per person (`agent_builtin`), all in `privateTables`. Migration 0113: the task of an action (`task_id`), `OpenAgentTasks` (the one count of what an agent has open for a person), `StartingIssue`, `TaskStarter`, `TaskWasTold` |
| `agent_request_advice.go` | Migration 0133: what an agent recommends for a permission request (`agent_request_advice`, in `privateTables`) |
| `agent_criterion.go` | Confirming a criterion for an accepted card, only while the run, the turn and the text are those of the card |
| `agent_limit.go` | Migrations 0117 and 0126 (`turns_unlimited`): a person's limits and pause per agent (`agent_limit`, in `privateTables`), `AgentDay` (tasks started and money spent in a day), `HoldAgentAction`, `UndoAgentAction` (the issue, its events and the action in one transaction), `AgentActivity` (a page of `agent_action` over a person's threads with an agent) |
| `agent_plan.go` | Migration 0119: plans (`agent_plan`, in `privateTables`): `DraftPlan` and `RevisePlan` (by revision), `BeginPlanProject`, `FailPlan`, `FilePlan` (every issue and the state in one transaction), `SetPlanStarts`, `BeginPlanStart` (one start per item, unless the person stopped it), `StartingPlans`, `ApprovedPlanStep` (whether an issue is a step of an approved plan) |
| `agent_rules.go` | `MakeAgentRulesChange`, `MakeProjectPermissionsChange`, `MakeDialogRuleChange`: each compares the old value and marks its action done in one transaction |
| `agent_note.go` | Migrations 0112 and 0136 (`agent_work_text_turn`, turns that rest on text of Work): a person's notes with an agent (`agent_note`), the lists switched off (`agent_note_off`), what a turn used (`agent_turn_note`) and the turns that rest on task output (`agent_task_output_turn`), all in `privateTables`; the limit and the doubles are checked as a note is stored |
| `thread_agent.go` | Migrations 0101 and 0102: a person's agents (`thread_agent`, in `privateTables`), their linked projects (`thread_agent_project`) and the upgrade notice (`thread_agent_notice`, `DismissThreadAgentNotice`), owner-checked; `CreateThreadFor` (a thread with an agent and its first Work sources), `AgentOfThread`, `DeleteThreadAgent` (with its owner's threads, through `erase`). Migration 0109: `shared`, the version of the instructions, another person's level (`thread_agent_choice`) and what a thread keeps of a deleted agent (`former_agent_id`, `agent_name`) |
| `thread_agent_group.go` | Migration 0105: a person's own groups of agents (`thread_agent_group`, `thread_agent_group_member`, both in `privateTables`), owner-checked: list, create, rename, fill, move, delete (through `erase`) |
| `thread_agent_setup.go` | Migration 0115: a person's setup of agents for a project (`thread_agent_setup`, in `privateTables`): answers, the job by client id, the proposal by revision, `CreateProposedAgent` (the agent and its place in `made_json` in one transaction), delete (through `erase`) |
| `model_preference.go` | Migration 0106: `ListModelPreferences`, `ModelPreferencesFor` (the scopes that count for a project and agent), `SetModelPreferences` (one scope, by revision) |
| `task_question.go` | Migration 0121: the `task.question` codec, `PatchTaskQuestion` (single fields, in one statement), `CloseTaskQuestion` (refused once a person took it over), `QuestionAnswered`, `EndedQuestions` |
| `task_choice.go` | Migration 0110: the `task.choice` codec (absent once the task runs on something else) and `OpenWork` (the tasks that use a subscription, or are about to) |
| `thread_sources.go` | Migration 0091: a thread's Work sources and each turn's record, both in `privateTables` and written through `withSecureDelete`; issue, task and spend reads for one project and window |
| `thread_report.go` | Migration 0094: a thread's reports and their revisions (`agent_report`, `agent_report_revision`, cascading from the thread, both in `privateTables`): `CreateReport` (limit, replay by client ID), `StartReportJob`/`SettleReportJob` (one pending job, base must be the latest), `ReviseReport` (edit or restore as the next revision), `GetReport`, `ListReports`, `ClearReportJob`, `PendingReportJobs`, `DeleteReport` (through `erase`), all owner-checked and written through `changeThread` |
| `thread_schedule.go` | Migration 0099: a thread's schedules and the turns they opened (`agent_schedule`, `agent_turn_schedule`, cascading from the thread, both in `privateTables`), owner-checked; `DueAgentSchedules`, `StartScheduledTurn` (opens or skips an occurrence and moves `next_run_at` in one transaction, `ErrScheduleMoved` for a second pass), `SettleScheduledReport` (revision and summary reply together), `TakeEndedScheduledTurns` (each ended run once) |
| `merge_follow.go` | Migration 0123: `MergeFollowed` (the projects that mark tasks done after their merge, and since when) and the single fields of `task.merge_follow`: `SetTaskMerge`, `SetKeepOpen`, `SetMergeHeld` |
| `thread_state.go` | Migration 0122: `agent_thread.active_at` (`threadActive`), `agent_thread_handled`, and `ThreadFacts`, all that decides the state of a person's threads |
| `thread_read.go` | Migration 0129: `agent_thread.unread_seq` and `marked_unread`; `ReadThread` (only what the window showed; a person's own mark only when they just opened it), `UnreadThread` |
| `agent_follow_up.go` | Migration 0116: news of the tasks a thread started and the automatic turns it opened (`agent_follow_up`, `agent_turn_follow_up`, cascading from the thread, both in `privateTables`): recorded once per task, run and event, `PendingFollowUps`, `CountFollowUps` (the caps), `FollowUpFacts` (real news or a loop, for an agent without a limit), `TakeEndedFollowUps` (each ended turn once) |
| `agent_merge_news.go` | Migration 0128: merges for Agent threads: `TasksToWatch` (started tasks whose request may still be merged), `UnheardMerges` (merges on record without a row in `agent_follow_up`), `KnowsOfMerge` (the agent closed the task because of it) |
| `agent_check_news.go` | Migration 0130 (`check_run.action_id`): checks that Agent threads ran: `ActionCheckRuns`, `FinishedAgentChecks`, `UnheardChecks` (all runs of an action ended, without a row in `agent_follow_up`) |
| `agent_bake_off_news.go` | Bake-offs that an Agent thread started and has not heard are ready: `UnheardBakeOffs` |
| `user.go` | Accounts (migration 0064): `UserRecord` (with the password hash), `CountUsers` (total, enabled admins), `CreateUser`/`GetUser`/`GetUserByUsername`/`ListUsers`, `UpdateUser` (`UserChange`; ends sessions on disable or a new password) and `DeleteUser` (through `erase`: the account's threads go by cascade), both refusing the last enabled admin (`ErrLastAdmin`) in their transaction; sessions (`CreateSession`, `SessionUser`, `TouchSession`, `ListSessions`, `DeleteUserSessions`, `DeleteSessionByID`, `PruneSessions`) and personal tokens (`CreateUserToken`, `TokenUser`, `TouchUserToken`, `DeleteUserToken`), all by SHA-256; migration 0071 adds `email` (unique when set, `ErrDuplicateEmail`, `GetUserByEmail`), `recovery_until`, the session's `method` |
| `operator_session.go` | The operator token's sign-ins (migration 0074): `OperatorSessionRecord` of kind session, link or first link, by hash, with the token sealed; `CreateOperatorSession`, `OperatorSession`, `TakeOperatorLink` (once), `OperatorTokenUnseen`, `DeleteOperatorSessions` |
| `sign_in.go` | Passkeys and single sign-on (migration 0071): `PasskeyRecord` (`user_passkey`: credential id, COSE key, sign counter, RP ID) with `CreatePasskey`/`ListPasskeys`/`GetPasskeyByCredential`/`UsePasskey`/`RenamePasskey`/`DeletePasskey`; `IdentityRecord` (`user_identity`: issuer and subject) with `CreateIdentity`/`GetIdentity`/`UseIdentity`/`ListIdentities`/`DeleteIdentity`; both deletes refuse an account's last way in (`ErrLastSignIn`, in one transaction); `CountSignIns`; `auth_secret` rows (`GetAuthSecret`/`SetAuthSecret`/`DeleteAuthSecret`, sealed) |
| `insights.go` | `ProjectInsights`: per-week cost (resumed-run deltas), waits rebuilt from the timeline (`waitSignalSQL`, `taskWaits`, `foldWaits`), outcomes/retries and schedule outcomes; `CrossProjectInsights` aggregates the same cost arithmetic by project, with unfiled tasks in a second read (`crossProjectSpendQuery`, each half on its own index); both split cost by billing mode with `runBillingSQL`/`billingSplitSQL` (`agent_billing.go`), as `SpendBetween` does; weeks cut in Go (`insightWeeks`) and passed as a VALUES CTE; `insightContext` sums the window's run context figures and lists the runs that stand out |
| `spend.go` | Spend limits: `SpendBetween` (recorded run cost in a window, resumed-run deltas, by `SpendScope`: all, one project, automations through `created_by_task_id`), `TaskSpend`/`ResetTaskSpend` (a task's total and `spend_base_usd`, the meter a person's reply resets), `SpendPolicy`/`SetSpendPolicy` (one revisioned row, `ErrSpendPolicyChanged`), `ProjectCostPolicies`, and the `spend_alert` once-only claims (`ClaimSpendAlert`, `PruneSpendAlerts`); `ProjectSpendBetween` in `project_cost.go` wraps it |
| `chat_spend.go` | What Agent chat cost (`chat_spend`, no owner or thread): `AddChatSpend`, `ChatSpendBetween` (which `SpendBetween` adds outside a project), `PruneChatSpend` |
| `template.go` | Task templates |
| `project.go` | Projects, scoped lists, adoption of unfiled rows; `DeleteProject` (refused while tasks exist) and `DeleteProjectAndTasks` (a sample: the project with its finished tasks through `deleteTaskRows`, one transaction, `DeleteRefusedError` reason `open` otherwise; `ProjectTasksHeld` is its check for other projects' dependants and subtasks, readable first), both over `deleteProjectRows` |
| `profile.go` | Archived named agents (`agent_profile`) and their skill links, read-only |
| `named_agents.go` | Migration 0118: `archiveNamedAgents` (copies each named agent's settings to its schedules and triggers, clears issue assignees with a note, archives the agents, in one transaction), `ArchivedAgents` (the counts behind the notice), `KeptReaders` (what kept settings read a skill or memory), the `kept_settings` codec |
| `skill.go` | Skills (including built-in metadata) |
| `skill_file.go` | A GitHub skill's supporting files: `ReplaceSkillFiles`, `ListSkillFiles` (with bytes), `ListSkillFileInfo` (without), `GetSkillFile` |
| `memory.go` | Scoped memories and filters |
| `queue.go` | `queueOrder` (band, `queue_rank`, age), admission counts, queue queries, follow-up `ChildTaskIDs`, `ListSubtasks`, `CountOpenSubtasks` (the parent's wait), `ListSubtasksOf` and `TaskTitles` (the dashboard's and task list's batched family reads) (slot counts: `CountSlotRunsByRepo` in `run.go`) |
| `rubric.go` | Rubrics and per-task checks |
| `check.go` | Project checks and `check_run` rows (with the commit and the state of the folder they ran on, migration 0120; queue, start/finish guards, prune to 5, `InterruptCheckRuns`, `LatestCheckRuns`), rubric `check_ids` codec |
| `dialog_rule.go` | Auto-answer rules (`dialog_rule`, migration 0060): CRUD, `DialogRuleFilter` (project, enabled only), `MarkDialogRuleUsed` (uses + last used) |
| `learning.go` | Learning inbox, fingerprints, status |
| `artifact.go` | Artifacts and summaries; `UpdateArtifact` keeps the replaced version; `CreateArtifactFrom` and `UpdateArtifactFrom` mark the reply block they apply in the same transaction |
| `reply_capture.go` | Which control blocks of a reply were handled (`reply_capture`, migration 0138): `ReplyCaptured`, `MarkReplyBlock`, `MarkReplyCaptured`, `ErrReplyBlockApplied` |
| `artifact_revision.go` | `artifact_revision` history: `insertArtifactRevision`, `pruneArtifactRevisions` (`MaxArtifactRevisions` 50, `MaxArtifactRevisionBytes` 32 MiB, held per store as `maxRevisionBytes`), `ListArtifactVersions`, `GetArtifactRevision`, `ErrRevisionNotFound` |
| `image.go` | Image bytes and metadata, linking to a task, pruning unsent uploads, `image_refs` JSON |
| `schedule.go` | Schedules (interval and calendar columns, migration 0026), due queries, narrow updates, the skip streak (`RecordScheduleSkip`, `ClaimScheduleSkipAlert`, migration 0043) |
| `trigger.go` | Inbound triggers, idempotency keys, fire records (`RecordTriggerIssueFire` for `action: "issue"`) |
| `issue.go` | Issues: per-project numbering (`issue_project`), `CreateIssue` (fingerprint dedupe), filters, rank renumbering, blockers, task links, labels, saved views |
| `issue_comment.go` | Issue comments (`CreateIssueComment`, `GetIssueCommentByExternal`, pending ones awaiting the tracker, `SetIssueCommentExternal`) |
| `issue_tracker.go` | A project's external tracker row (`PutIssueTracker` clears links when the target changes), sync outcome, per-issue links (`SetIssueExternal`, `GetIssueByExternal`) |
| `agent_setup.go` | Project-setup sessions and proposals |
| `claude_account.go` | Additional Claude config dirs |
| `agent_billing.go` | Billing modes per paying plan (`ListAgentBilling`, `AgentBilling`, `SetAgentBilling`: Claude accounts, ChatGPT, OpenCode Go, and OpenCode's Mistral/Google provider accounts) and `runBillingSQL`/`runModelProviderSQL`, the mode a run's cost falls under (its own `run.billing`, else the paying plan's current mode from the task's model, else `api_key`), which `SpendBetween`, Insights and the task meter split on |
| `agent_login.go` | `AgentLoginRecord` (sealed value), `ListAgentLogins`, `GetAgentLogin`, `SetAgentLogin` (upsert keeping `created_at`), `DeleteAgentLogin` (migration 0062, keyed like `agent_billing`) |
| `claude_token_retirement.go` | `RetireClaudeTokens`, `ListClaudeTokenRetirements`, `DeleteRetiredClaudeTokens`, `EndClaudeToken`, `ForgetClaudeTokenRetirement` (migration 0141) |
| `claude_run_usage.go` | `ClaudeRunUsage`, `ListClaudeRunUsage`, `SaveClaudeRunUsage` (keeps the newest per machine, account and sign-in), `DeleteClaudeRunUsage`, `DeleteRunnerClaudeRunUsage` (migrations 0095, 0140): the plan usage Claude Code reported |
| `agent_account_defaults.go` | Each agent account's default agent platform, model and effort (migrations 0084 and 0096, keyed like `agent_billing`): `ListAgentAccountDefaults`, `SetAgentAccountDefault` (upsert), `DeleteAgentAccountDefault` (called when a Claude account is removed) |
| `bake_off.go` | Bake-offs (migration 0028): `CreateBakeOff` (bake-off + contender tasks in one transaction), `GetBakeOff`, `ListBakeOffs`, `SetBakeOffDecision` (keep or close, once via `decision IS NULL`), `SetBakeOffIssue`, `OpenBakeOffs`/`UnannouncedBakeOffs`, `BakeOffTasks` (contenders' statuses for many bake-offs at once), `ClaimBakeOffReady` (the once-only ready alert, migration 0072), `deleteOrphanBakeOffs` (called from `deleteTaskRows`), `TaskWaitSpans` (time a task waited on the human) |
| `task_edit.go` | `EditQueuedTask` (conditional on `status='queued'`; clears a hold and usage-limit marker, refreshes `task_fts`), `RenameTask`, `ReorderQueue` (listed tasks take the listed order within their slots, then the queue is renumbered `queue_rank` 1..n), `DeleteTask` (`DeleteRefusedError`: status, dependants, children) and `deleteTaskRows`, the per-task cleanup shared with retention; `task.context_inputs` codec |
| `queue_hold.go` | `SetTaskQueueHold` (only while `queued`); `SwitchTask` (guarded update of agent kind/account/config dir/model/effort, clearing `queue_hold` and `usage_limited`, returning `SwitchTaskResult` with the previous hold; never touches `done`); `task.queue_hold` JSON encode/decode |
| `search.go` | FTS5 over tasks and messages |
| `library_search.go` | FTS5 over artifacts (visible text, indexed by the store), skills and memories (kept in sync by triggers); `SearchLibrary`, open-time backfill; `ArtifactVisibleText` (one block per line, for text diffs) |
| `settings.go` | `setting_override` rows (`ListSettingOverrides`, `ApplySettingsChange`: upserts, deletes and `settings.changed` events in one transaction), `ListSettingsEvents` (with the pause events) |
| `release_state.go` | The single `release_state` row (migration 0086): `GetReleaseState`/`SaveReleaseState` for the last run and seen versions and the cached release manifest result |
| `pause.go` | `pause` rows: `ListPauses`, `SetPause`/`ClearPause` (row change and its `platform.paused`/`platform.resumed` event in one transaction, only when a row changed), the pause event types |
| `webhook.go` | Webhook delivery log: `CreateWebhookDelivery`, `ListWebhookDeliveries`, `DueWebhookDeliveries`, `NextWebhookAttemptAt`, `RecordWebhookAttempt` (only while pending), `PruneWebhookDeliveries` |
| `project_member.go` | Project membership (migration 0070): `project_member` (a role per project for an account whose `app_user.all_projects` is 0), `replaceProjectGrants`, `attachProjectGrants`/`projectGrants` (on every read of an account: by id, by name, listed, by session), `RowProject` (the project of a task, artifact, template, skill, … through the `projectRowTables` whitelist); grants go with the project in `deleteProjectRows` and with the account in `DeleteUser` |
| `notify_people.go` | Each person's notifications (migration 0069): `ListNotifyPrefs`/`PutNotifyPrefs` (`notify_pref`, one row per account), watches (`WatchTask`, `UnwatchTask`, `TaskWatchers`, `WatchedTasks`; `task_watch`, dropped with the task in `deleteTaskRows` and with the user in `DeleteUser`) |
| `notification_read.go` | What each person read in the notification tray (migration 0146): `NotificationReads`, `MarkNotificationsRead` (never back in time); `TaskStatusSince`, when tasks came into their present state |
| `notify.go` | Push devices (`ListPushDevices`, `UpsertPushDevice` keyed by endpoint, `UpdatePushDevice`, `RecordPushResult`, `DeletePushDevice`; `user_id` names the owner), the VAPID key (`GetPushKey`, `EnsurePushKey`: first write wins), held notifications (`HoldNotification`, `HeldChannels`, `ListHolds`, `ReleaseHolds` into one delivery in one transaction, `DeleteHoldsExcept`) |
| `connection_tool.go` | What a project decided about a connection's tools, and the form its server last described: `ConnectionTools`, `SeeConnectionTools` (never touches a decision), `DecideConnectionTools` |
| `sandbox_move.go` | A project's change between sandbox and host: `SandboxFacts` (all it reads), `MoveProjectSandbox` (facts, plan and writes in one transaction), `SandboxMoves` |
| `connection.go` | `ConnectionRecord` (sealed `env`/`headers`), connection CRUD with its `connection_project` list, `ErrDuplicate`, project opt-outs (`ConnectionOptOuts`, `SetConnectionOptOut`) |
| `registry_login.go` | `RegistryLoginRecord` (sealed password), registry login CRUD with its `registry_login_project` list, `GetRegistryLoginFor` (by registry host) |
| `runner.go` | `RunnerRecord` (token SHA-256, limit, what it last reported), runner CRUD, `RunnerByTokenHash`, `DeleteRunner` (refused while a task on it has not ended: `ErrRunnerInUse`; frees projects), `ActiveRunnerRuns`, `CountSlotRunsByMachine`, `CountLiveTasksByRunner`; migration `0065_runners.sql` adds `runner` and `runner_id` on task, run and project; `0066_runner_pools.sql` adds `runner.labels` and `runner_pool` on project and task |
| `runner_pool.go` | `EncodeRunnerPool`/`DecodeRunnerPool` (the `runner_pool` column: `''` none, a JSON label array otherwise), `PlaceTask` (fixes a pooled task's runner and folder once, conditional on it being unplaced and not running; `ErrAlreadyPlaced`) |
| `secret.go` | `SecretRecord` (sealed value), secret CRUD for project, shared and personal secrets (empty `project_id`, `secret_project` list; personal ones carry `owner_user_id`, migration `0067_personal_secrets.sql`, and only `GetPersonalSecretByName`, `ListPersonalSecrets` and `PersonalSecretsFor` return them; `GetSecretByName` ignores case; `SharedSecretsFor`; `DeleteSecret` revokes open requests), consent requests (`LatestSecretRequest`, conditional `DecideSecretRequest`, `PendingSecretRequestCounts`) |
| `share.go` | The allow-list tables of a scope of projects: `replaceShare` (inside the caller's transaction), `shareProjects` |
| `backup.go` | `VACUUM INTO` backup (owner-only file; `.zst` delegates to `BackupCompressed`, `.gz` writes the legacy gzip format; `BackupAside` runs it on a second read-only connection (`openAside`) so the single store connection stays free), JSON export, bounded retention deletes (`DeleteTerminalTasksBefore` pages candidates, checks recorded worktree paths outside the transaction (an optional callback adds logging), re-checks guards, then returns deleted snapshots → `deleteTaskRows`; `DeleteTerminalTasksBeforeWithRuns` also captures run session ids for post-commit scratchpad cleanup) |

`storetest/` (test-only helper): `Open`, `WriteTemplate` give tests in other
packages a byte copy of one migrated template database, built under the
triggering test's deadline and rebuilt by the next test if that build fails.
The bytes are cached on disk across test binaries, keyed by
`store.SchemaDigest` (`migrate.go`) and the SQLite driver version.

Migrations `0001_init.sql` … `0035_connections_secrets.sql` are additive (numbers may skip). Read the
header comment of the migration touching the area you change.

### `internal/herdr`

| File | Contents |
| --- | --- |
| `doc.go` | Package contract: framing, single-use control connections, subscriptions |
| `client.go` | `Client`, `New`, `NewReconnecting`, calls, capacity, readiness, close |
| `pool.go` | Control-connection cap (`defaultMaxConns = 8`) |
| `conn.go` | One JSON frame per line, correlation, malformed-frame tolerance |
| `peer_linux.go`, `peer_other.go` | `PeerPID`: the process listening behind a unix socket (`SO_PEERCRED`); `Client.ServerPID` is the runtime's, from the latest dial |
| `wire.go` | Request/response/notification frame types |
| `types.go` | Snapshot, workspace, pane, agent, event types |
| `version.go` | The herdr range: `MinProtocol`/`MinVersion`, `VerifiedProtocol`/`VerifiedVersion`, `InstallURL`; `ProtocolError` (with `Config.AcceptNewer` a newer protocol passes) and `BinaryError` |
| `session.go`, `session_unix.go`, `session_other.go` | Socket path, headless session bootstrap; `Config.ServerArgs`/`LogPath` start another server binary (the built-in host), `ReplaceStaleSocket` removes a socket nothing listens on |
| `subscribe.go` | Dedicated event connection and subscriptions |
| `reconnect.go` | Background reconnect/backoff supervisor |
| `agent.go` | `agent.*` calls (start, prompt, read, keys, status) |
| `workspace.go` | `workspace.*` calls |
| `pane.go` | `pane.process_info`, `PaneRun` (`pane.send_input`), `PaneSetSize` (`pane.set_size`, built-in host only) |
| `notification.go` | `notification.show` |
| `errors.go` | `APIError`, `IsCode`, `ErrClosed` |

Wire facts and captured frames: [notes/herdr.md](notes/herdr.md).

### `internal/termhost`

The built-in terminal host (`[runtime] backend = "direct"`), served by
`delta-agent host`. Linux and macOS. Other systems build with `ErrUnsupported`.

| File | Contents |
| --- | --- |
| `doc.go` | Package contract |
| `run.go` | `Run` (lock `<socket>.lock` with the pid inside, listen, serve until cancelled or retired), `PID`, `Supported`, `ErrRunning`, `ErrUnsupported` |
| `retire.go` | `host.retire` (Delta Agent's own): agrees only with no workspace and none being created (`creating`), then refuses `workspace.create`; `Retired` closes once the answer is written, and `Run` stops |
| `lock_unix.go`, `lock_other.go` | The flock behind `Run` (`lockHost`) and `PID` (`hostLocked`); the stub for other systems |
| `host.go` | `Host`: socket server, `dispatch` of the protocol-22 methods (`ping` reports `Options.Build`), workspaces, `agent.start`/`prompt`/`wait`/`read`/`send_keys`, `pane.set_size` (Delta Agent's own; size bounds `MinRows` … `MaxCols`), `events.subscribe` fan-out, pane environment (`paneEnv`, `strippedEnv`, `withoutTaskScopes`), shell choice |
| `attach.go` | `pane.attach` (`Host.attach`): one long-lived connection per attached terminal, `pane.frame` events from `buildFrame` (the rows that fit, clipped, the bottom of a taller screen), `AttachInput` lines written to the pane, `pane.closed`; `resolveAttach` (agent name, pane id or workspace label) |
| `attachclient.go` | `Attach`, the client side: dials the socket, forwards keys until `DetachKey` (Ctrl-]), sends resizes (and with `Resize` sets the pane's size by `pane.set_size` on start and every resize, `PaneSizeFor` clamping it; `ResizeError` when the first fails), and `painter` draws frames on the alternate screen, rewriting changed rows only, with a status footer |
| `pane.go` | `pane` (PTY, `vt.Terminal`, reader loop, `resize` of the PTY and the screen under one lock, gentle close: SIGHUP, SIGTERM after `termGrace`, SIGKILL after `killGrace`) and `agent` (lifecycle by foreground process group; `applyVerdictLocked`: `uiSeen`, idle settle, `setupGrace` after a startup dialog, `fallbackReady`); `read` for herdr's sources and formats |
| `status.go` | `classify`: per-agent screen rules (Claude, Codex, OpenCode, Antigravity CLI, generic) returning working, blocked, idle or no verdict; an `early` idle (Codex's launch box, `codexComposerReady` false) counts only once the UI was seen; a question Codex asks in passing (`prompt.InPassing`) reads working |
| `keys.go` | herdr key names to terminal bytes for `agent.send_keys` and `pane.send_input` |
| `quote.go` | `commandLine` (shell quoting, fish aware), `notifyDesktop` |
| `pty_unix.go`, `pty_{linux,darwin}.go`, `proc_{linux,darwin}.go`, `pty_other.go` | PTY open, window size, foreground process group, process info from Linux `/proc` or macOS `sysctl`; the stub for other systems |
| `status_test.go`, `pane_test.go`, `keys_test.go`, `quote_test.go`, `host_test.go` | Rules against the `internal/prompt/testdata` captures, status transitions, a host end-to-end run with a fake agent over the real client |
| `live_codex_test.go` | `TERMHOST_LIVE=codex` only: the installed Codex launched in an untrusted folder, read idle only on a configured session |
| `attach_test.go`, `attach_host_test.go` | Frame viewport and clipping, the painter against an emulated terminal, and attach end to end: typing, resize, detach, a closed pane, `--resize` (`TestAttachResize`) |

### `internal/vt`

| File | Contents |
| --- | --- |
| `vt.go` | `Terminal`, `New`, `Options` (`Reply` for terminal queries), `Write`, `Visible`, `Recent`, `Rows` (per-row ANSI, clipped, for attach), `Title`, `Progress`, `AltScreen`, `Synchronized`, `Cursor`, `CursorVisible` |
| `parse.go` | Escape-sequence parser (CSI, OSC, DCS, ESC) |
| `ops.go` | Screen operations: cursor, erase, insert/delete, scroll regions, modes, alternate screen |
| `style.go`, `render.go` | SGR state and rendering in herdr's ANSI format |
| `width_table.go` | Wide and zero-width character table |
| `vt_test.go`, `herdr_fixture_test.go` | Emulator tests; byte-for-byte comparison with herdr's captures |

### `internal/orchestrator`

| File | Contents |
| --- | --- |
| `orchestrator.go` | `Deps`, `New`, sentinel errors, bus, health, `BeginShutdown` (cancels starts in flight, refuses new ones) and `Close`, `StartReconcile` and boot snapshot; `cfg` is an `atomic.Pointer[config.Config]` read through `conf()` |
| `settings.go` | Live settings: `conf()`, `worktreesEnabled()`, boot `loadSettings` (skips invalid overrides), `UpdateSettings`/`ResetSettings` → `changeSettings` (validate via `Overrides.Apply`, persist, swap, then `settingsApplied`: kick the queue, retention or webhook loop), `layerSettings` (stored rows over the file, one by one) and `StoredConfig` (the same for doctor), `StoredRuntimeConfig` (the boot/CLI runtime backend overlay), view types `EditableSettings`, `SettingValue`, `WebhookSettingView`, `WebhookPatch`, redacted `settingsEventPayload` |
| `tasks.go` | `CreateTask`, `GetTask`, `ListTasks`, `Queue`, `Dashboard`, task warnings |
| `updates.go` | Opt-in release check and What's new: `initReleaseState` (fresh install marks its version seen; an upgrade keeps the previous seen version), `UpdateStatus`, `WhatsNew`, `MarkWhatsNewSeen`, `CheckUpdates` (manual policy and refusal errors), `checkForUpdate`/`updatePreconditions` (daily interval, offline, configured URL), `StartUpdates`/`updateLoop`/`autoCheckUpdates` and `kickUpdateCheck`; `ErrUpdatesUnavailable` |
| `run.go` | `StartTask`, `StopTask`, `RetryTask`, `MarkDone*`, start/stop attempt machinery, prompt delivery, state settlement, transcript tailing with `recordUsage` and the post-run `recordExitUsage` |
| `scratchpad_agent.go` | `scratchpadCleaner` (local cleaner, then the agent's tree when `[agent_user]` is set and the local tree reports missing), `cleanAgentScratchpad` (traverse grant on the binary's folder, then `scratchpad.CleanAsAgent`: the reference scan here and `runScratchpadAgent`, `sudo -n -u <agent> delta-agent scratchpad-clean`) |
| `scratchpad_cleanup.go` | Post-done and post-retention Claude scratchpad cleanup, per-project opt-out, done/start/active finalization guard, first-session-run threshold and `scratchpad.cleanup` timeline audit (a runner's run with `runner`); a runner's run goes to `cleanRunnerScratchpad` |
| `scratchpad_runner.go` | `cleanRunnerScratchpad`: a runner's run cleaned there (`scratchpad/clean`), its own tree, then with `[agent_user]` the account's (`agentUserOn` the runner, traverse grant on `Facts.Executable`'s folder); away is an `error`, an older runner `unsupported`; `cleanOnRunner` reads the answer as `scratchpad.RemoteResult` |
| `lifecycle.go` | `canTransition`, `canStartAttempt`, `canStop`, `canMarkDone` |
| `background.go` | `syncBackground` (review ⇄ waiting from the transcript's jobs once the reads have caught up, 5 s settle grace; open subtasks keep it waiting), `settledStatusLocked` (jobs or open subtasks turn a settle into waiting), `jobsSince` |
| `sub_issues.go` | A task that coordinates its issue's sub-issues: `renderSubIssuesSection`, `subIssuePlan` (blockers, attempts, state), `checkSubIssue` and `linkedBlocks` (a linked block, handled once per message), `deliverSubIssues` (automatic outcomes and refusals, 8 s settle grace, 30 s retry), `subIssueBase` (worktree base), `completeSubIssueTasks` and `closeSubIssues` (the human's verdict) |
| `subtask_wait.go` | A parent waits on its open subtasks: `noteSubtaskChanged`/`noteSubtaskParent` (from `publish` and deletes), the loop (`startSubtaskWaitLoop`, `SyncSubtaskParents`), `followSubtasks` (review ⇄ waiting, guarded on run and status, `agent.status` with `reason: "subtasks"`), `subtasksOpen` |
| `queue.go` | Admission loop (`drainQueue` → `dependencyStatuses`, `applyUsageHolds`, `admitQueuedGated` with this server's memory gate, then `applyMemoryHolds`), global/per-repo limits on active tasks (review/waiting hold no slot; `slotsInUseLocked` adds start attempts without a run row to the store count, under `o.mu`), `QueueFullError`, `queueEpoch` (`currentQueueEpoch`, `bumpQueueEpochLocked`: an edit, delete or reorder voids a pass that read the queue before it) |
| `task_edit.go` | `EditTask` (`planQueuedEdit` validates like `CreateTask` and re-renders the context; `editedRubric`; `checkDependency` cycle walk; rename-only once out of the queue; kind/account changes clear the hold and usage marker), `DeleteTask` (worktree stat, `queuedTaskBusyLocked`, issue activity), `recordTaskDeleted` (shared audit/SSE/issue/bake-off follow-up), then `removeTaskScopeDir`, `ReorderQueue`; `TaskInUseError`, `WorktreeExistsError` |
| `spend_limits.go` | Spend limits for API-key billing: the platform policy (`SpendStatus`, `SetSpendPolicy`), budget holds (`platformCostHold`, `costAdmission`/`costHold`, which also apply the project policy), the task limit (`taskLimit`, `enforceTaskSpend` after each usage update, `pauseForSpend` → `needs_input` + Esc, `stopForSpend` after three interrupts, `resumeSpendLocked` on a person's reply), and alerts (`sendSpendAlert`: timeline, desktop, `spend_alert` webhook; the 30 s `startSpendAlertLoop` → `checkSpendBudgets`) |
| `chat_spend.go` | Agent chat under the spend limits: `chatBilling` (who pays for an account), `checkChatBudget` (before a turn, report job or scheduled run), `budgetReached` (the failure code) and `recordChatSpend` |
| `usage.go` | Limit-aware queue: `UsageSource`, `SetUsageSource`, `PutUsageSnapshot`, the 60 s `usageGate` cache, `trustedProvider` (exact kind/account), `assessUsage` (holds on the paying plan from `planAccount`, narrows the windows to the task's model, fails open), `windowsFor` (the windows a model draws on, for whatever judges a plan) and `exhaustedWindow` (the full one that decides), `holdMessage`/`planName`, hold/release/account-switch timeline rows, `checkUsageHold` for manual start, `UsageExhaustedError` |
| `usage_limit.go` | Usage-limit marker: `task.usage_limited` timeline rows, `markUsageLimited`/`clearUsageLimited` under `usage.holdMu` with switching-guard suppression for old runs, lazy snapshot marking, `isUsageLimitText` and screen/stored-transcript detection, `PutUsageSnapshot` |
| `limit_stop.go` | The fact that a usage limit stopped a task: `limitStop` (`TaskView.limit_stop`), `limitError` (the run ended on an error marked `usage_limit`), `readStop` and `readLimitError` (window and reset), `noteLimitAtStart`, `noteSilentLimit` (Antigravity CLI, from the plan's reading) |
| `task_choice.go` | Choosing a new task's subscription, model and effort (`CreateTaskInput.Choose`): `settleChoice` (snapshot, decision, reservation), `storeChosen`, `choiceSnapshotOf` (menus, usage, sign-ins, policy; no lock held), `ChoiceRequest`, `ChoiceError`, the `task.model_chosen` event |
| `task_choice_score.go` | `chooseModel`: the decision from a snapshot alone, with `closeToLimit`, the weight of open tasks and the share an agent's start leaves free (`keptFree`) |
| `named_model.go` | The names people use for a model, read against what is offered (`namedOptions`): the exact version for a start and its card (`exactModel`), a family or version for a template (`templateModel`) |
| `task_choice_table.go` | `difficultyFits`: which model lines and effort suit small, normal, hard and very hard work |
| `task_switch.go` | Switching a usage-limited task: `TaskSwitchOptions` (configured, installed and project-policy-allowed built-in subscriptions with usage for `switchModel`, the model a switch starts with there), `SwitchTask`/`SwitchTaskAs` (human gate, validation, pause/policy checks, switching/admission/move guards, active-run stop and non-startable stop, guarded store switch, `task.usage_limited`/`queue.released`/`task.switched` rows, spend reset, fresh start with handoff), `SwitchStartError`, `msgSwitchedStart` |
| `task_switch_session.go` | Keeping the session in a switch between Claude Code accounts: `canKeepSession`, `shareClaudeSession` (the log goes to the other account's folder), `forkArgs`, the message to go on and the status lines |
| `task_switch_recommend.go` | What to go on with after a usage limit: `recommendSwitch` (the recommendation, or why there is none and the first reset) and `goOnWith`, decided from a `choiceSnapshot` alone |
| `chat.go` | `Conversation`, `SendMessage`, `SendKeys`, `Terminal`, repo list, `Settings` view (effective values plus `editable`, `webhook_settings`, `restart_required`, `history`) |
| `agent_route.go` | `agentRoute`: start, status, send, dialog, answer and interrupt of a run's agent; `routeOf`/`routeTo` pick it by `model.Run.Transport`; `terminalRoute` is the terminal app |
| `bridge_session.go` | `bridgeRoute` and `bridgeSession`: an agent behind a bridge (launch, send, answer, reconnect after a restart, status events), the bridge's files and their cleanup, on this machine or a runner (`bridgeFiles`, `bridgeLeftovers`), a runner's lost connection (`connect`, `rejoinBridgeSessions`); `bridgeAgent` is what differs per agent, `runTransport` picks a new run's route |
| `codex_session.go` | `codexBridged`: Codex over `codex app-server` (launch arguments and their checks, policy per turn, interrupt) |
| `claude_session.go` | `claudeBridged`: Claude Code over `claude --print` with stream-json, its plan usage, and `claudeAsksFirst`: what its terminal app would ask before it starts (folder trust, the repository's MCP servers), which keeps a run on that app |
| `acp_session.go` | `acpBridged`: a custom agent over the Agent Client Protocol (new, resumed and loaded sessions, permission requests, where its log is), the MCP connections and the model it passes on (`connect`, `chooseModel`), and `canResume` |
| `codex_dialog.go` | `agentAsk`, a structured request as a dialog, for every agent; Codex's requests (command, edit, permissions, questions, MCP) as `model.Dialog`, and a chosen option as the reply; no I/O |
| `claude_dialog.go` | The same for Claude Code: tool approvals, questions, plans |
| `dialog.go` | `AnswerDialog` (claim → `answerClaimed`, the verified path a rule's answer shares; `liveAgent.rule` records it `by: rule`, with `request` and `call` for a command the agent's log named), option navigation, verification, multi-select; `setPending` hands a recognised request to `claimRule` before it caches the dialog, and `noteUnreadLocked`/`recordUnread` write `dialog.unrecognised` once per episode of a screen it cannot parse; `shownPending` serves the cached dialog and its text masked (`maskDialog`, request included), or withholds them while `maskBlocked` |
| `dialog_rules.go` | Auto-answer rules: CRUD and `normalizeDialogRule` (prefix without shell operators, relative path globs without `..`/`.git`, fetch hosts or `*.domain`, MCP `server` or `server/tool-glob`), matching (`matchDialogRules`, `commandAllowed`, `workdirPath`, `resolvesInside`, `globMatch` with `**`, `domainAllowed`, `toolAllowed`), `ruleCandidateLocked`, `claimRule` (a `ruleOutcome`; claims both needs-input notices) and `startRuleAnswer` → `runRuleAnswer`/`answerAsRule` (waits on an answer in flight, `ruleAnswerWG`), failure path (`dialog.rule_failed`, `forgetDialogNotice`, `ruleFailed`), `ruleSummary`; `answerWaitingByRules` offers waiting dialogs to a rule just created or left enabled |
| `dialog_confirm.go` | Requests the agent's log names: `needsLog`/`toolByLog`/`byLog`/`asShown`, `confirmWrapped` (one command the drawn lines show among the open shell calls of the agent's log, none unknown, not answered by a rule before), `confirmTool` (every open call of OpenCode's `<server>_<tool>` not answered yet names the same server and tool, no script unknown), `splitDirectTools` (a direct call of that name split by the run's configured MCP servers), `confirmClaudeTool` (every recorded open call of the dialog's server, not answered by a rule, is the same tool, no record unknown), `confirmRequest`/`recheckRequest` (read `transcript.PendingCommands`, `PendingTools` or the run's records through `claudeToolCalls`; the recheck counts a shell call, a direct tool call or a Claude MCP call in `ruleCalls`, never a script's), `holdForLog`/`holdDialogNotices`, `confirmLater`/`retryConfirm` (reads again while the log lacks the call), `shownDialog` (keeps what the log named on the cached dialog) |
| `claude_tool_hook.go` | Records of Claude's MCP calls: `claudeToolHookArgs` (modes that may ask, not Windows) writes the run's `hook.sh` (`toolHookShell`: stdin to `calls/call.XXXXXXXX`, renamed to `.json`, exit 2 when it cannot) and `settings.json` (`toolHookSettingsJSON`: PreToolUse for `mcp__.*`, plus the run's other settings, since Claude Code reads only the last `--settings`) under `toolCallsDir` (`<state dir>/tool-calls/<instance>/<run>`, in the agent's home when it has one; `<instance>` as in `containerInstance`, so instances sharing that home never sweep each other's) and returns `--settings=`; `claudeToolCalls` reads them and removes ended calls' records; `sweepToolCalls` removes ended runs' folders and prunes live runs' records |
| `claude_run_usage.go` | Plan usage from Claude runs: `claudeStatusLineSetting` writes the run's `statusline.sh` (`statusLineShell`: saves its input as `statusline.json`, or `statusline-own.json` on the machine's own sign-in, then runs the user's or project's own status line, `claudeOwnStatusLine`), `collectClaudeRunUsage` stores new readings from `sweepToolCalls`, `chatUsageTap` takes them from an Agent chat's stream, `ClaudeUsageRows` gives the usage reader those of the sign-in each account uses now (`claudeOwnIdentity`) |
| `claude_usage_ask.go` | `askClaudeUsage`: Claude Code's own `/usage` for accounts whose runs reported nothing once they rest, and for queued tasks held on an old reading; at most every 15 minutes per machine and account |
| `unreported.go` | Questions herdr reports `idle` (Claude's external imports): `unreportedOn` (screen check via `prompt.Asking`), `parkUnreported`, `unreportedNext` (after an answer), `stillUnreported` (idle observations), `unreportedGone`/`dropUnreported`, `watchAfterDialog`/`afterDialog` (post-answer watch until the transcript echoes the initial prompt: park on the next question, or one Enter for a brief typed before the UI started, or on Codex the brief typed again when it is lost; started whether the answer leaves the agent idle or working; the task stays `running` meanwhile, `activeRun.holdsSettle`, and `replayStatus` settles it after), `errUnreportedDialog` |
| `open_question.go` | Keeps a turn from settling while its agent asks something the runtime reads idle: `parkIfAsking` (before every settle) and `askingOn` (the screen, then `transcript.OpenCalls`), `parkAsked` (reads again while no options are found), `questionLogged` (the tailer saw a question call: look at a settled task once more), `parkIfStillAsking` (that look, also after a restart) |
| `dialog_subagent.go` | Requests of Antigravity CLI's subagents: `answerSubagent` (in the subagent's own view, and back), `watchSubagents` (the tailer's look at the screen while subagents run) |
| `turn_error.go` | `turnError`: the error of a turn that just settled, from the agent's own log (`transcript.LastTurn`, on a runner through `PathTranscriptPending`), masked, for the `error` of `turn.settled` |
| `brief_lost.go` | A Codex or Antigravity CLI brief lost behind the folder-trust question: `briefOn` (in the input box, echoed above it, or gone), `retypeLostBrief` (types it once more and waits for the turn, `prompt.retyped`; `activeRun.briefRetyped` keeps it to once per run), `tookBrief` (a session log of the checkout already holds the brief, `transcript.FindCodexSessionByPrompt` or `FindAgySessionByPrompt`, or the runner's `PathTranscriptOpen` for a runner task; a runner that cannot be asked counts as yes) |
| `opencode_startup.go` | `awaitOpenCodeComposer`: before an OpenCode run's brief, waits for the composer's agent row and recovers "Session location unavailable" (Enter, then Enter on the picker's own directory; `agent.recovering`), else `errOpenCodeLocation` (`agent_location_unavailable`) or a timeout (`agent.ready_unconfirmed`, brief typed anyway). A model still marked "(unavailable)" (OpenCode 2.7, until its provider is loaded) counts as loading |
| `opencode_mcp.go` | The MCP servers an OpenCode run has configured: `opencodeMCPServers` finds the run's private `opencode serve --stdio --port 0` (`opencodeRunServer`: `findAgentPID`/`findServer`; refused in a container, as the agent user, without a private server), reads its one loopback listener and `OPENCODE_PASSWORD` from `/proc` (`opencodeServerEndpoint`, same network namespace and process before and after; the password never kept or logged), and asks its `GET /api/mcp` for the session's directory (`listOpenCodeMCP`); `opencodeMCPList` replaces it in tests |
| `agent.go` | Agent start/ready/status (`waitAgentReady` ends early with `errAgentExitedAtStart` once the agent is no longer listed; `exitScreen` keeps its last lines), initial prompt delivery markers |
| `model_choice.go` | A family's version: `ResolveModel` (for any caller, by kind, account, runner and directory), `resolveRunModel` (a run at its start), `runModelChoice` (what a resumed session keeps), `modelFamilies` (the menu's), `refuseUnresolvedModel` (the guard on every path to a CLI) |
| `model_preferences.go` | A person's preferred order and blocks: `EffectivePreferences` (`Check` one subscription and model, `Usable` for several, `PreferenceRefusal` and `PreferenceError` say why), `checkAgentPick` (what an agent names), `markBlocked` (the menus), and the settings themselves (`ModelPreferences`, `SetModelPreferences`) |
| `claude_allowed_models.go` | `claudeModelRules`: which Claude versions the account's, project's and machine's settings allow (`availableModels`, `deniedModels`, `availableModelsMatch`) |
| `agentmodel.go` | Model/effort precedence, per-kind validation, launch args (Claude `--session-id`, OpenCode `session.create`, Antigravity CLI `--mode auto` on every run but Ask first plus `--model`/`--effort` with efforts `none`–`max`); Antigravity CLI's model menu parses `agy models` TSV (`id<TAB>label`), groups matching effort variants by base model id with per-model efforts and suffix-free labels, resolves its `settings.json` default (variant or base id/label, case-insensitive, raw fallback) to the base id and caches successful listings; while Delta Agent holds a provider key, the OpenCode model menu and default model come from a private server with a placeholder key (`opencodeLoadedAPIAtOn`, `heldOpenCodeEnv`). OpenCode 2.7 answers for a new folder before it is loaded, so `waitOpenCodeLocation` polls `plugin.list` before `model.default` and `model.list`; where the background service cannot answer (Delta Agent holds a provider key, which only runs get; everything in a container) `opencodePrivateScript` keeps one private `opencode serve --stdio` up for the polling and the call; an empty list falls back to the ids of `opencode models` |
| `permissions.go` | Permission modes: the per-CLI mapping (`permissionLaunchFor`, OpenCode's ordered `opencodePermissionConfig`, Antigravity CLI's `--mode`/`--settings` JSON), `PermissionModes` (GET /api/permission-modes, with `cli_defaults` read from each CLI's config, including Antigravity CLI's `agentMode`/`toolPermission`), task resolution (`resolveTaskPermission`), the agent ceiling (`permissionWithin`, `limitAgentPermission`, `authorizePermissionEdit`, and `authorizeAgentMessage` for messages to a live task), library and automation resolution (`libraryPermission`, `automationPermission`) and `runPermissionLaunch` (drops OpenCode's `--standalone` and Antigravity CLI's `--mode auto`, already added by `launchArgs`) |
| `agy_rules.go` | `keepAgyRules`: adds the person's own Antigravity ask and deny rules to the list a mode passes in `--settings`, which would replace them |
| `recover.go` | Rebuilds a run's conversation from the agent's own log (`recoverTranscript`, boot-time `recoverEndedTranscripts`) for Claude, Codex, OpenCode and Antigravity CLI, cut at an ended run's `ended_at` by `messagesUntil`; Antigravity CLI's session id is found from the brief when none was recorded (`FindAgySessionByPrompt`); a gathered Codex rollout's injected instructions are dropped (`withoutCodexInstructions`); `recordRecoveredUsage` and the `pane_lost` reconcile call `storeClaudeRecount`, which recounts a Claude run up to its `ended_at` with the backfill's `recountClaudeRun` (a runner's run on its runner, `runnerClaudeLogCount`) and never lowers stored usage; `openLocalRecovery` finds and opens the log here, `importRecovered` drains it, `recoverEndedRun` is one run of the pass (also the runner's) |
| `runner_recover.go` | A runner's ended runs: `recoverRunnerTranscripts` (after `reconcileRunner`, once per runner for each start, `runnersRecovered`), `openRunnerRecovery` (`transcript/open` with `Until`, through `locateRunnerLogs` for the run's runner, a `remoteSource`), `runnerClaudeLogCount` (`transcript/claude-recount`) |
| `redact_backfill.go` | `ScrubStoredText` / `ScrubStoredTextOffline`: masks every `store.ScrubTables` row with its project's masker (JSON columns string by string, an issue's held hashes rehashed), rewrites changed rows, records `secrets.scrubbed` per task and `secrets.scrub_pass` on the timeline, then checkpoints; a searched table's changed rows are rewritten in pieces of at most 32 rows and 32 KiB (`scrubChunk`); `scrubPass` limits a pass to projects and pauses after each page and piece for at least as long as it held the store's one connection (`scrubPause`, `pacePause`, shared with the trim and image cleanup) |
| `scrub_auto.go` | The server's scrub after a save: `queueScrub` (called by secret and connection create/update and a project switching a connection on) adds the projects a value newly reaches (`secretReach`, `connectionReach`); `StartSecretScrub` (serve) runs `RunQueuedScrub` in the background, one pass per batch of saves, marked `automatic` on the timeline; `Close` cancels it and waits up to 10 s |
| `message_images.go` | One-time stored-image cleanup (`message-images-v1` in `data_backfill`, cursor in `data_backfill_progress`): `CleanupMessageImages` starts from the saved scan cursor, pages all messages with `store.ScrubPage`, replaces JSON image blocks with text placeholders via `transcript.ReplaceImageBlocks`, rewrites changed rows and their `message_fts` rows in `scrubChunk` pieces with `store.ScrubRewriteOrdinary` (FTS5's ordinary delete) after marking the progress row `needs_merge`, pauses after each page read, rewrite and merge step for at least as long as it held the connection (`pacePause`), saves the cursor after each page, merges the message search index in bounded steps (`mergeMessageSearch`) when rows were rewritten to drop the replaced terms, checkpoints the WAL and marks the backfill done; logs start, progress and done; `StartMessageImageCleanup` (serve) runs it in the background, resuming after an interruption, and `Close` cancels it and waits up to 10 s |
| `redact.go` | `maskerFor` opens a project's secret values, loaded connection env/header values and every sign-in Delta Agent holds (`heldLoginValues`) into a `secretMasker` (exact match of each value and its HTML/JSON-escaped forms, longest first, ≥4 bytes; then `maskTokenShapes`); `maskerForWrite` refuses with `ErrSecretsLocked` while `maskBlocked`; `maskerForTask`; `MaskJSON` masks the strings of a stored JSON document. Used by the tailer, `recoverTranscript`, `Terminal`, the served pending dialog (`shownPending`), the stored copy of a chat message, artifacts, issues and comments, the issue fix note, memories, check output, dialog answers, webhook deliveries and the tracker client |
| `redact_shapes.go` | `maskTokenShapes`: credential shapes (vendor prefixes such as `sk-`, `ghp_`, `xoxb-`, `AKIA`; private-key blocks; `Authorization`/API-key headers; URL passwords and query keys; `*_TOKEN=`-style assignments) become `[token KIND]`, `[token]`, `[password]` or `[private key]`; needles gate each regexp, contextual shapes need a value with a letter and a digit |
| `capabilities.go` | Agent descriptors, binary checks, resume args (Antigravity CLI `--conversation`), capabilities, `resumeCandidate` (+ `sessionHasConversation`: retry resumes only a session that got a turn); `AgentPlatforms` fills each platform's version and tested range through `agentPlatformVersion` |
| `agentversion.go` | `agentVersionForRun` reads the host binary (cached by path, size and mtime) or the launched image by ID (`internal/container/agentversion.go`), through `readRunnerAgentVersions` on a runner (hello fallback for older host probes only). `warmContainerVersions` checks the default image for Settings; `agentVersionCache` (one probe per key at a time, a failure kept a minute); `WarmAgentVersions` at boot; `recordAgentVersion` after `agent.started` stores `run.agent_version`/`agent_compat`, writes `agent.version` and says a version outside the range once per task (`server.status.agentVersion.*`) |
| `screen_capture.go` | `CaptureScreen` (`GET /api/tasks/{id}/screen-capture`): the latest run's visible screen with its styling, masked (`captureMasked` gives up the styling when the plain text held a secret), the agent's version and range, what `prompt.Parse` read; writes `screen.captured` |
| `knowledge.go` | Context composition (`composeTaskContext`: the agent's own sections, then Delta Agent's; built-in guides as pointers) and delivery prompt |
| `context_fit.go` | The 16 KiB cap (`fitTaskContext`: Delta Agent's sections out first, then skills cut, then the end), its trim marker, the `task.context_trimmed` event and the run's status line |
| `platform_core.go` | The Delta Agent core: the reply guide (short chapters and a summary of at most 10 lines, with Markdown and Mermaid visuals) and protocol text rendered beside a task's context (`renderPlatformCore`, `renderRepliesGuide`, `composeTaskContextParts` in `knowledge.go`), the file Claude's `--append-system-prompt-file` and OpenCode's `OPENCODE_CONFIG_CONTENT` instructions name (`prepareCore`, `opencodeCoreConfig`), Codex's inline `developer_instructions` (`codexCoreArgs`), the core at the head of custom agents' and Antigravity CLI's briefs (`withCore`), and the compaction window every Claude, Codex and OpenCode run gets (`compactionWindow`; `autocompactArgs`, `envClaudeCompactWindow`, `opencodeWindowConfig`; never Antigravity CLI) |
| `ids.go` | Prefixed random IDs, slug/agent name/workspace label |
| `profiles.go` | Archived named agents: list, read, work, stats; every write refused (`RefuseProfileWrite`) |
| `named_agents.go` | What replaced named agents: `namedAgentsArchivedMsg` and `refuseProfile` (work that still names one), `keptProfile` and `taskKept` (kept settings where the agent stood), the paused reasons, `ArchivedAgents` |
| `library.go` | Skill and memory CRUD/filters (the `…As` variants take the caller); `SkillFiles`/`SkillFile` read a GitHub skill's stored supporting files for the skill dialog |
| `library_gate.go` | An agent's write to skill or memory text later tasks read unasked (`skillReach`, `memoryReach`), kept settings' readers included (`keptReaders`), is a human gate while anything the project configures runs above its own mode (`projectPermissionTargets`, `authorizeLibraryReach`); the same holds a template's change and delete (`authorizeTemplateWrite`) |
| `skill_sources.go` | GitHub skill sources: `ScanSkillRepo`, `ImportSkillRepo`, `PullSkillSource`, `ListSkillSources` (clone in a temp dir, at most two at once); `storeSkillFiles` keeps each skill's supporting files |
| `projects.go` | Project CRUD, import between projects, built-in skill seeding on create |
| `files.go` | `ProjectTree`/`ProjectFile`/`ProjectGitStatus` for the file pane, on this machine or through a runner (`projectFilesPlace`); `projectRoot` for the checkout actions (refused for a runner's project); maps `projectfs` sentinels onto `ErrInvalid`/`ErrNotFound` |
| `checkout.go` | The file pane's branch switcher: `ProjectCheckout`, `SwitchProjectBranch` (serialised by `switchMu`, refused with `ErrCheckoutBusy`), `PullProjectBranch`, `FetchProjectBranch` (`fetchUpstream`, one fetch per machine, repository and remote) and `checkoutUsers`, the active tasks working in a work tree on the same machine; on the checkout `projectCheckoutPlace` names, which for a project on a runner or pool is the runner's |
| `checkout_update.go` | A pull or switch of a main checkout by the server, apart from who asks for it: `pullFacts` and `switchFacts` (where it would go, and each thing in the way), `moveCheckout` (exactly there, under `switchMu`), `checkoutProblem` (a failure in words, without what Git printed) |
| `rubric.go` | Rubric CRUD, task snapshot/checks, done gate, criterion ↔ check binding |
| `checks.go` | Project check CRUD, `checkRunner` (per-task generation, 2-task slots per machine: `slotsFor`), review/manual queueing (a runner's task: `reviewRunner` first, else `checks.skipped`), sequential batches, timeline + `check.updated` |
| `checkexec.go` | `runCheck` (a runner's task on its runner, host `sh -c`, the check's container with `[container]` on, or sudo as the agent with `[agent_user]`; no fallback to the server's user), `runIsolatedCheck`, `checkProcess`/`hostCheckProcess`, `runCheckProcess` (`checkrun.RunProcess` with `checkCgroupRoot` and `checkKillWait`: process group or session, timeout/cancel kill through `signal` when set, the scope's `cgroup.kill` first for SIGKILL and after exit, a bounded wait after SIGKILL, `cleanup` after exit), `checkResultOf`, token-free env, 64 KiB tail |
| `runner_checks.go` | `runRunnerCheck`: one `/v1/checks/run` call per check on a runner's task, bounded by the check's timeout plus `runnerCheckSlack`; a cancelled call stops it there; a lost tunnel or an unknown answer is `error`. Isolated as here on a runner with `checks-isolated-1` and its facts: `runnerContainerCheck` (`ensureRunnerContainerImage`, then `CheckRunRequest.Container`; the container is tracked live during the call), `runnerAgentCheck` (`prepareAgentCheck` on the runner, `probeRunnerAgentCheck` through the same call, the sudo line as `Argv` with `EnvKeep`, `Session`, `AgentUser`), `runnerScopeCheck` (`checkScopeOn` with the runner as the machine, `XDG_RUNTIME_DIR` kept for systemd-run only); `checkIsolation` words why an isolated check cannot start (an older runner, `409 check_start`) |
| `checkagent.go` | `[agent_user]` checks: `agentCheckProcess` (`prepareAgentCheck`, machine-aware: the account and `grantAgentWorkspace` on this machine or a runner; then a probe and the check through `sudo -n -u <agent> -H -- /bin/sh -lc`, `agentCheckEnv` = `agentCheckEnvNames` (keep names + `PATH`), a session of its own, stopped by `checkrun.AgentStop`) |
| `checkscope.go` | Host and agent-user checks in a transient systemd scope: `scopeCheck` over `checkScopeOn` (machine-aware: when a run there would get one, `systemd-run --user --scope` with `taskScopeProperties`, `--expand-environment=no` and `OOMPolicy=continue` where `systemdRunSupportOn` (in `taskscope.go`, shared with the run wrapper and Agent replies) finds systemd-run accepts them, unit `delta-agent-check-<task>-<check run>.scope`, `XDG_RUNTIME_DIR` for systemd-run only), `checkScopePrelude` (`oom_score_adj`, cgroup report on fd 3); `ParseCheckScopeUnit` (task/check-run ids of `delta-agent-check-*.scope`, used by uninstall); the stop through the reported cgroup's `cgroup.kill` is `checkrun`'s `scope.go`; without a systemd user manager `checkCgroupPrelude` (a cgroup of Delta Agent's own beside the runs', removed after the check: `checkScope.remove` → `checkrun.Process.ScopeRemove`) or `checkRanksPrelude` |
| `checkcontainer.go` | `[container]` checks: `containerCheckProcess` (`oneShotSpec` + limits, `containerEnv` by name, `delta-agent-check-<check run id>`, `/bin/sh -c`, through the relay on `allowlist`), `removeCheckContainer` (by name once the client ends), `trackCheckContainer`/`untrackCheckContainer`/`checkContainerLive` (the sweeps, here and on a runner, keep only this process's live check containers) |
| `taskhome.go` | The home of a sandboxed run: `taskSandboxHome` (own or its agent's, per agent and sign-in), `runHomeChanges`, `containerRunHome` |
| `agent_notice.go` | Claude Code's warning an admin accepts for the server: `AgentNotices`, `SetAgentNotice`, `skipsClaudeWarning` |
| `sandbox_recipe.go` | The sandbox recipe of a run: `sandboxRecipe` (pure: mode + project + task), `sandboxMode`, `modeWithin`/`sandboxRank`, `projectSandboxed`, `runSandbox` (before the start, from `run.go`), `SetProjectSandbox` (hosts and limits), `SandboxReadsOnly` (the run token), `sandboxNetworkSection` |
| `project_place.go` | Sandbox or host for a new project: `checkRunsIn`, `canRunIn` (and whether the sandbox can start there), `ProjectPlaces` (that answer before a project exists) |
| `sandbox_move.go` | A project to the sandbox or to the host: `planSandboxMove` (pure: every value that changes), `PreviewSandboxMove`, `MoveProjectSandbox` (human gate, one transaction, refused on another revision), `SandboxMoves` (the record) |
| `sandbox_engine.go` | Whether the sandbox can start on a project's machine, as `doctor` says it: `sandboxEngineCheck` |
| `sandbox_cli.go` | How an agent CLI starts in the sandbox: `sandboxCLIs` (one start per CLI, its web search switch), `startsUnchecked`, `uncheckedLaunch`, `sandboxWebSearch` (the recipe's rule), `checkPermissionForKind` (a custom agent's mode needs the sandbox), `runPermissionStatus` |
| `opencode_home.go` | `takeOpenCodeHome`: one OpenCode command at a time in a home tasks share |
| `sandbox_questions.go` | What a sandboxed run asks a person: `raiseHost` (from the gateway) and `raiseRunnerHost`, `createQuestion` and its limits, `AnswerSandboxQuestion` (human gate; lists the host, decides, then tells the gateway), `openedHosts` (a gateway opened again), `tellAnswers`/`tellUntold` (late answers as a message), and what the lists show (`viewQuestions`, `askedBy`, `askingTasks`) |
| `sandbox_push.go` | A push a sandboxed agent asks for: `RequestTaskPush`, `readSandboxPush` (takes the commits, every refusal), `askPush`, `pushAllowed`, `carryPush` (one exact commit, `worktree.PushExact`) |
| `sandbox_bwrap.go` | The recipe without containers: `sandboxBubblewrap` (which engine, or why none), `heldLimits`, `newBox` (home, tool folders, mounts; refuses Delta Agent's state and the server's own program), `prepareBoxScope` (the wrapper, through `boundWrapper` of `taskscope.go`), `ensureBox` (probe before the agent is typed), `runInBox` (a CLI's one-shots), and the run's own view of the machine: `host.forRun`, `readHome`, `runReadHome`, `transcriptsOf` |
| `agent_too_old.go` | `StartRefusedError` (a start a person can solve, 409 `start_refused`), `openCodeTooOld` and `agentCopy` (which copy of a CLI a task starts, and how to update that one) |
| `sandbox_check.go` | What runs beside the agent of a run with a recipe: `sandboxedCheckRun`, `sandboxCheckContainer` and `sandboxCheckBox` (a check), `openCheckGateway` (its own, which asks nobody) and `checkGatewayLive` (the sweeps), `runInRunSandbox` (OpenCode's commands at a start), `runnerSandboxShot` (what a runner needs for both). `internal/runner/sandbox_check.go` does the same there |
| `sandbox_values.go` | Hosts and limits of a run in the sandbox: `combineSandbox` (server + project + task), `UpdateProjectSandbox`, `ProjectSandbox`, and what keeps an agent from widening them: `taskSandbox`, `setTaskHosts` (a person's hosts on a held task), `inheritedSandbox`, `authorizeSandboxReach`, `authorizeSandboxAutomation`, `authorizeSandboxStart` |
| `container_gateway.go` | Run gateways: `SetContainerAPI` (the API a gateway serves, then reopen), `containerGatewayMode` (`full`, `allowlist`, else none), `containerSpecNetwork`, `containerGatewayRoot` (`<data dir>/container/gw`, else `$XDG_RUNTIME_DIR/platform-gw/<instance>` when a socket path would be too long), `gatewayPolicy` (agent's model hosts + `allow`), `openRunGateway`/`sharedGateway`/`openGateway` (0700 folder, `mode` file, `egress.Listen`, or on the relay transport `listenGatewayTCP` with the `port` file), `gatewayRelayName`/`gatewayRelayKey` (`platform-gw-<run>`, the shared one with the instance), `ensureGatewayRelay` (volume, relay container with the gateway's port, replaced when stopped or on an older port), `gatewayRelayLive`, `sweepGatewayRelays`/`sweepGatewayVolumes` (from `sweepContainers`), `noteEgressBlocked` (`container.egress_blocked` + status line, once per host:port, 20 per gateway), `closeGateway`/`closeContainerGateways`, `sweepContainerGateways` (reopen live runs' gateways from their folders, remove ended runs'), `ensureContainerGateway`/`probeGateway` (the relay container first, then socat and an HTTP answer on the socket from a container like the run's; every relay start probed; fails an allowlist start), `containerNetworkSection` (`## Network` on `allowlist`) |
| `task_commits.go` | The commits of a task with a Git folder of its own: `takeCommits` (here or on the runner), `settledCommits` (refuses while one waits for a person), `showCommits`, `offerCommits` (before a follow-up), `taskGitSpec` (at a start), `releaseTaskGit`, `sweepTaskGits` |
| `kept_commits.go` | The commits that were kept apart from a task's branch: `KeptCommits`, `KeptCommitDiff`, `SettleKeptCommit` (human gate; uses or drops one, here or on the runner) |
| `subtask_branches.go` | The subtasks' branches in the Git folder of the task that delegated them: `subtaskBranches` (which, in what order, and why not), `offerSubtaskBranches` (at a start and before a follow-up), `branchNotes` (what an outcome says of them) |
| `gitguard.go` | `openGuard` (reads the recorded repositories at start and adds existing worktrees and folders), `guardAgentRepository` (before the agent user gets a folder, here or on a runner) |
| `git_look.go` | `noteGitMounts` (before a container starts), `watchGit` (the sweep: a replaced read-only file, a program in the configuration, a `.git` that leads elsewhere; here or on a runner), the task's warnings about them |
| `agentuser.go` | `[agent_user]`: `agentUser` (account, sudo), the wrapper's sudo line and keep list (`agentLaunchSnippet`, `agentKeepPrelude`, `DELTA_AGENT_AGENT_ENV`), `prepareAgentAccess` (home view check, then `grantAgentWorkspace`: ACL grants on workspace, git dir, ancestors; `refuseStateExposure` refuses a tree holding the data dir, database or secrets key), `reclaimAgentWorktree` (before a worktree removal, the agent grants the server's uid `rwx` on the folders it owns), `agentReadHome`/`claudeReadConfigDir` (the home view) |
| `uninstall.go` | `delta-agent uninstall` helpers: `ParseTaskScopeUnit` (task/run ids of `delta-agent-task-*.scope`), `OwnsTaskScope` (mark file in `<data dir>/task-scope`, else the run's wrapper scripts, bounded reads), `StripAgentAccess` (`setfacl -R -x` the agent user's entries on project/worktree trees, ancestor entries and leftover ACL masks) |
| `container.go` | `[container]`: `prepareRunScope` (container wrapper, else `prepareTaskScope`), `prepareContainerScope` (runtime, home, mounts, the run's gateway and its mount, network, proxy env on `allowlist`, link named after the agent, wrapper), `containerMounts` (workspace and git common dir at their own paths, `hooks`/`config` read-only; `refuseStateExposure`), `containerLimits` (`[task_scope]` memory), `containerWrapperScript` (`DELTA_AGENT_AGENT_ENV` → `--env NAME`; the relay before the agent when the run has a gateway), `containerDefaultPlan`/`containerPlan`/`containerPlanForTask` (the project's image: settings + devcontainer through `container.ResolveImage`; an unusable definition fails the start, before the gateway opens), `ProjectContainerImage` (`GET /api/projects/{id}/container-image`), `ensureContainerImage` (`container.ImageStatus`, then `container.EnsureImage` once for concurrent starts, timeline `container.image_build|pull|ready`), `statePaths` (data dir, database, key: refused in mounts and build contexts), `runCLISandboxed` (the run's agent sandboxes its commands: seccomp profile written, `Spec.SandboxProfile` set), `ensureContainerSandbox` (probe container before the agent is typed, passes cached 5 min per engine/image/agent; failure fails the start), `containerRuntimeGuess` (engine name for the catalogue, no probe), `startContainerSweep`/`sweepContainers` (remove ended runs' containers and check containers no live check owns), `runInContainer`/`runContainerOnce` (one-shot `opencode api`, codex flag probe, sandbox probe), `oneShotSpec` (the task-like spec those and checks share; on `allowlist` the shared gateway and relay), `baseOneShotSpec` (without a gateway), `refuseOpenListener` (a `full` container that would reach Delta Agent's own listener while it takes no token is refused) |
| `dbwatch.go` | `dbWatch`: every 10 s compares `store.DataVersion` (`PRAGMA data_version`) to notice commits to `delta-agent.db` by another process; logs, counts them for the dashboard and `/api/health` (`ExternalDBWrites`) and publishes `resync` |
| `thread.go` | Private thread operations, validation and owner-scoped notifications |
| `thread_jail.go` | The jail an Agent reply's CLI runs in: the Bubblewrap mounts (`chatJail`, `bindLinked` for shared libraries), where it is allowed (`jailPlatform`, `jailAllowed`), starting it with files passed by descriptor (`startJail`), and what its end means (`jailExit`) |
| `thread_codex.go` | A reply through `codex app-server` in that jail: the copy of the sign-in without its refresh token (`readCodexSignIn`), the turn's tools over stdio, errors as turn failures (`runCodexTurn`) |
| `thread_turn.go`, `thread_claude.go` | Private turn admission, streaming, stop, recovery and isolated Claude Code execution: `claudeChat` runs one `chatStep` (`actStep` with the turn's MCP tools, `answerStep` without tools for reports, `searchStep` with `WebSearch` only) |
| `thread_cli_probe_test.go` | `DELTA_AGENT_TEST_CHAT_CLI` only: Codex, OpenCode and Antigravity CLI in the jail of `chatSandbox` against a scripted model; the tools they offer it, what they reach, load and listen on. The verdicts are in `docs/runtime-model.md` (Other agent CLIs) |
| `thread_choice_codex.go` | Codex as a chat's choice: where it is offered (`codexPlatform`), its models and efforts (`codexChatModels`), the checks for a turn (`resolveCodexChat`), a model without a price (`codexUnpriced`), its entry in the picker |
| `thread_choice.go` | The account, model and effort a thread runs on: `chatRunFor` (settled and checked for each turn, report job and scheduled run), an agent's default (`resolveDefault`), the automatic choice under a block (`automaticChat`), which accounts Work allows a person (`workAccounts`), `ChatChoiceError`, and what the picker offers (`ChatChoices`) |
| `thread_actions.go` | What an Agent turn does in Work: the turn's credential and limits (`TurnTools`), the checks per call (`actionPerson`), when a change waits (`approvalFor`), carrying out, what a card shows (`describeActions`), `DecideAgentAction`, boot recovery, the `actions` element and taint of later turns (`earlierTurns`), and the registry type `agentAction` |
| `thread_action_tools.go` | `agentActions`: the read tools (projects, issues, tasks, usage; bounded, masked) and the list of all actions |
| `thread_tool_areas.go` | `toolArea` and `toolAreas`: which actions stay direct in `tools/list` (`list_projects`, `issues`, `tasks`, `notes`) and which load on demand through `load_tools` and run through `call_tool`; `AgentActionNames` for the route-classification check |
| `thread_overview_tools.go` | Reads of what waits on the person, subscription limits, search, insights, members, connections and runners, each from its Work screen's function, narrowed to the projects the turn reaches |
| `thread_issue_actions.go` | The actions on issues: `create_issue` (with sub-issues), `update_issue`, `comment_issue`, `triage_issue` (accept, dismiss, merge); when one reaches a tracker (`issueReach`), the names on the timeline (`acting`, `byAgent`), old values (`issueValues`), text that loads nothing (`inertMarkdown`) |
| `thread_task_actions.go` | The actions on tasks: `start_issue`, `start_task`, `reply_task`, `retry_task`, `stop_task`, `reorder_queue`; the task's id from the action's (`taskIDFor`), names of subscriptions (`namedSubscription`), what a task is told (`agentMessage`) |
| `thread_task_options.go` | The options of a task an agent starts (`taskOptions`): into the start (`fill`), its checks (`check`, `mayRunIn`, `mayWaitFor`), changed by the person (`withOptions`), their names on the card (`optionNames`), and `list_task_options` |
| `thread_task_manage.go` | `edit_task`, `start_queued_task`, `link_task`, `unlink_task`, `follow_up_task`, `hand_back_subtasks`: what each refuses an agent, when a link waits (`issueWorkAsks`), what a restart left |
| `thread_code_question.go` | `ask_code`: its input and checks (`planAskCode`), whether the earlier task takes the next question (`takesNextQuestion`, `sessionOver`), asking it (`askAgain`), what a restart left (`madeAskCode`) |
| `task_question.go` | A question about the code is held to reading: which CLIs enforce it (`enforcesReadOnly`), the check at every start (`questionRefusal`) and edit, what its task never gets (`questionInput`, `questionContext`), its brief (`questionBrief`), what it reads (`recordQuestionSource`), a person who takes it over |
| `question_done.go` | How a question ends: the 2 s loop (`questionPass`), the conditions (`questionVerdict`, `questionChanged`), marking done bound to the judged turn (`closeQuestion`) or leaving it with the reason (`holdQuestion`), the next question of a session that is back (`askNext`), removing its worktree a day later (`cleanQuestions`) |
| `thread_answer_action.go` | `answer_task`: which question an agent may answer (`prompt.Question`), by its options or in its own words, through the task's answer route; what a restart left (`madeAnswer`) |
| `thread_waiting_notify.go` | `agent_waiting` for every reason of **Needs you**, off by default: a tap on the event bus and a look every minute |
| `thread_state.go` | The one state of an Agent thread, decided on each read from `store.ThreadFacts`: `threadNeedsOf` (every reason to need its person), `ListThreads` (order, counts, pages), `HandleThread`, `showTaskChanges` (SSE for a change of a task that decides a state) |
| `thread_read.go` | `ReadThread`/`UnreadThread`: whether a thread is unread, apart from its state |
| `thread_options.go` | `replyOptions`: the answers a reply ends with; the web's `suggestedReplies` in Go, both held to `testdata/reply_options.json` |
| `thread_follow_ups.go` | News of the tasks an Agent thread started: finding it (`followUpEvent`, `noteSettledTasks`, `noteMergedTasks` for a merge), `agentTaskSettled` (the one place to hook what follows on a settled task), `mayFollowUp` (how often: the row, `agentMayGoOn` for the day and the pause, and without a limit `FollowUpFacts` for a loop), the automatic turn (`followUpThread`) and what it is told (`taskNews`), what the thread shows (`DescribeThreadFollowUps`), `tellAgentWaits` |
| `thread_sensitive_actions.go` | The declaration of a sensitive action and what the engine holds it to: the role, the signed-in session, the typed confirmation, the change on the card, the events |
| `thread_protected_branches_action.go` | `change_protected_branches`, the first sensitive action |
| `thread_task_decision_actions.go` | Sensitive actions about a task: `change_task_permission`, `switch_subscription`, `lift_spend_pause`, `confirm_criterion`, and `get_task_choices` that lists what can be proposed |
| `request_advice.go` | `recommend_answer`: the id of each time a dialog is open, what the agent recommends for it, and how that request ended |
| `thread_secret_actions.go` | `list_secrets` and the sensitive `save_secret`; what both credential cards share: refusing a value from the agent (`noValueIn`), the reason, the projects |
| `thread_connection_actions.go` | The sensitive `save_connection`: the card with the exact command or address, and the edit it stands for |
| `thread_delete_actions.go` | `delete_tasks`, `delete_issues`, `delete_project`: their cards, what is typed, items left out, the deletion |
| `thread_delete_facts.go` | What those cards show: branches with unmerged work (unknown is not merged), sub-issues, tasks, a project's contents; what changed since |
| `thread_agent_rules_action.go` | `change_agent_rules` (level, limits, permissions and pause of the person's own agents, a sensitive action) and `list_agents` |
| `thread_agent_alone.go` | `turnReach.alone`: what an agent does without asking, for the card, worked out by `approvalFor` |
| `thread_turn_reach.go` | `turnReach`: less freedom counts from the next call, more from the next turn |
| `thread_project_permissions_action.go` | `change_project_permissions` (permission modes, done after the merge), a sensitive action; `keepOthers` for an edit that began earlier |
| `thread_dialog_rule_action.go` | `change_dialog_rule`, a sensitive action, and `list_dialog_rules` |
| `thread_settings_actions.go` | `get_project_settings`, `change_project_settings`, `change_spend_limits`: cards with old and new values, the check that a value moved, and the links for what stays with the person |
| `thread_project_actions.go` | `create_project`: its input and checks (`planCreateProject`), making and linking the project, a clone that goes on after the call (`startActionClone`, `endActionClone`), what a restart left (`madeProject`) |
| `project_folder.go` | A project's new folder, for New project and `create_project`: `resolveFolder`, `newFolder` (its place), `folderWork` (filled beside its place, moved there once complete, removed when it fails), `makeProjectFolder` (with a Git repository) |
| `thread_research.go` | Web research of a turn: `researchTurn` (search, read, the `web_pages` element), which addresses are read (`researchPages`), budgets, `webInstructions`, live progress and the stored record |
| `thread_proposals.go` | Filing a thread's selected briefs as triage issues: target checks, per-proposal outcomes, replay |
| `thread_files.go` | A thread's private files: limits (`ThreadFileLimits`), `FileRefusedError` (with the sheets of `sheet_required`), name cleaning (`<file>: <sheet>`), upload through `datafile.ReadSheet`, preview paging; the turn's `files` part (`threadTurnFiles`, shared 128 KiB budget as sent, truncation marked), `withTurnFiles`, `turnStdin` (escapes `@`, caps stdin at 512 KiB) and `fileInstructions` |
| `thread_proposal_status.go` | `ThreadProposalStatuses`: each filed issue as it is now (the newest `MaxThreadProposalStatuses`), redacted to its key where the caller no longer reads the project |
| `thread_notes.go` | Notes of Agent mode: which ones a turn, report or scheduled run may use and is sent (`usableNotes`, `withNotes`, `rankNotes`), masking and limits (`cleanNote`), the person's list and switch |
| `thread_note_actions.go` | `save_note` and `list_notes`, with the check that a shared agent's instructions do not become one |
| `thread_library_actions.go` | `list_library` and `get_library`, and `save_skill`, `save_memory`, `save_template`, `decide_learning`, which always wait for a card |
| `thread_agents.go` | Agents of Agent mode: create, change, delete, `CreateThreadFor`, the link check (`checkThreadProjects`, `ErrAgentBound`), what a new chat attaches (`startProjects`) and a turn's `agent` element with `agentInstructions` |
| `thread_agent_access.go` | Who may use an agent (`agentFor`, asked at every use; `checkThreadOpen` for a thread) and who may change one (`mayChangeAgent`, the owner), the agent as another person has it (projects, level), why it is out of reach, `SetThreadAgentLevel` |
| `thread_agent_limits.go` | How much an agent does by itself for a person: `limitReached` (under `agentStarts`), the share kept free of a subscription (`keepsFree`), `PauseAgent`, `ErrAgentPaused`, and `agentMayGoOn` for a turn it begins by itself |
| `request_merges.go` | Noticing that a person merged a task's request on its Git host, apart from what follows: `requestsInReview` (through `prStatusCache` and `lookupPullRequest`), `watchMerges` (the tasks Agent threads started, in every project), `noteMerge` (`pr.merged`, once), `requestHolds` |
| `merged_done.go` | What follows in a project that switched it on: the 30 s loop (`followMerges`), the conditions (`mergeRecords`, `mergeTree`), marking done bound to the judged turn (`closeMerged`) or the reason once (`noteMergeHeld`); `MergedTasks` (the preview) and `KeepTaskOpen` |
| `thread_control_actions.go` | `pause_project`, `resume_project`, `stop_all_tasks` and `watch_task`: the brakes of one project and watching a task for the thread's person; what a stop-all would stop and did stop |
| `thread_finish_action.go` | `finish_task`: an agent on Autopilot merges a task it started and marks it done. `finishGate` (who may, the one place for it), `finishFacts` and `finishTree` (what has to hold), `readyToFinish` (all of it, before each step), `mergeForAgent`, `markDoneForAgent`, the refusal on the task (`finishRefused`, once per state) and `agentFinish` for the task view |
| `thread_close_action.go` | `close_task`: an agent marks a task done that it judges done, and merges nothing. `closableBy` and `closeGate` (who may, and whether it needs a card), `closeRecords` and `closeTree` (what has to hold; `mergedHere` and `closeRequest` for the work), `closeTask`, and what `get_task` says of it (`closingOf`, `requestShown`) |
| `thread_close_issue.go` | `close_issue`: an agent closes an issue that it judges done. `issueGate` (who may), `issueRecords` and `issueFacts` (what has to hold), `doneWork` (whether the work of a done task is merged, also after its folder is gone), `closeIssue`, and what `get_issue` says of it (`issueClosingOf`) |
| `thread_issue_assignee.go` | Who an agent may assign an issue to or filter a view on: enabled members of the project (`memberAssignee`) |
| `thread_issue_status.go` | `cancel_issue` and `reopen_issue`: always a card, with the reason in the issue's history and what stays as it is named on it |
| `thread_issue_views.go` | `save_view`: an agent saves a new filtered view of issues |
| `publish.go` | A push by the server, apart from who asks for it: `publishFacts` (what would go out, and each thing in the way), `publishBranch` (exactly that commit, and one request through `openProjectRequest`), `publishFailure` (a failure in words, without what Git printed) |
| `thread_push_action.go` | `push_task`: an agent has the branch of a task pushed and a request opened. `pushableBy` (who may), `pushShown` (what the card shows and the person accepts), `pushTask`, `madePush` (what a restart finds), `describePush` and what `get_task` says of it (`pushOf`) |
| `thread_checkout_actions.go` | `fetch_project`, `pull_branch`, `switch_branch` and `clean_up_branches`: what each takes, what the card shows and the person accepts (`shown`), what an agent may have removed (`agentCleanupBlock`, `pickCleanup`), what a restart finds |
| `thread_automation_actions.go` | `list_automations`, `get_automation`, `save_schedule`, `save_trigger`, `run_automation`, `pause_automation` and `resume_automation`: what each takes, what the card shows and the person accepts (`shown`), the masking of trigger secrets, the next runs of a waiting card, what a restart finds |
| `thread_bake_off_actions.go` | `get_bake_off`, `create_bake_off` and `keep_bake_off`: how contenders are resolved for the card (`resolveContenders`), what the card shows and the person accepts (`shown`), what a restart finds |
| `thread_check_actions.go` | `list_checks`, `list_rubrics`, `run_checks`, `propose_check` and `save_rubric`: what each takes, who may, what the card shows and the person accepts (`shown`), how checks ended in words for the news (`checkOutcomeOf`), what a restart left |
| `thread_plans.go` | Plans: the tools `draft_plan`, `revise_plan` and `get_plan`, the person's edit, every rule and the circle (`checkPlanIssues`), what a later turn is told (`threadPlansPart`), a plan as it stands in Work now (`DescribeThreadPlans`) |
| `thread_plan_approval.go` | Approving a plan: `filePlan`, its new project first (`approveWithProject`, `settlePlanProject`), what a restart left (`recoverThreadPlans`), the switch for its starts (`SetThreadPlanStarts`) |
| `thread_plan_starts.go` | The work of a plan starts by itself: the loop (`SyncPlans`), what holds all of it (`planHold`), what one item waits for (`planItemWait`, `blockerWait`, `branchWait`), the start (`startPlanItem`) and which refusals pass (`passes`) |
| `thread_plan_close.go` | An agent on Autopilot that finished the task of a step also closes its issue (`closePlanIssue`): the one way an issue is closed without a person, with every condition for it (`closeStep`) |
| `thread_agent_activity.go` | What an agent did for a person (`AgentActivity`) and putting an issue edit or triage decision back (`UndoAgentAction`) |
| `thread_agent_groups.go` | The person's own groups of those agents: name, agents and place checked, the owner's `thread.updated` |
| `thread_agent_setup.go`, `thread_agent_setup_input.go` | Agents proposed for a project: answers and edits, the job (one isolated step without tools, admitted like a report), what is fixed whatever the answer says (`readSetup`, `setupChoice`), approving through `CreateThreadAgent`; what the model is sent, with the bounded read of the repository (`scanOffered`, `readSetupRepository`) |
| `thread_sources.go` | Work sources: selection checks, windows in the person's zone, per-turn re-check and the bounded `work_sources` element, masked titles and cites |
| `thread_reports.go`, `thread_report_parse.go` | Private reports: limits, `ReportError` codes, generation and refine as an isolated turn (same admission, slot, `pausedFor`, input), stop, edit and restore as revisions, reads that re-check Work sources, boot interruption; the forgiving parser (`parseReport`, `parseSection`) and `reportMarkdown` |
| `thread_schedules.go` | Schedules of private threads: create, change and Run now; `runDueAgentSchedules` on the scheduler's tick (skip reasons, the 15-minute wait for a busy thread), `ownerReader` (the owner's access and role at the run), `startScheduledTurn`, `saveScheduledReport`, and `announceScheduledTurns` with the neutral notification |
| `voice.go` | Dictation: `VoiceStatus` (enabled, provider, host, loopback, offline availability), `Transcribe` (`ErrVoiceOff`, `ErrVoiceMoved` when the destination agreed to is not the current one, offline refuses a hosted endpoint, `speech.CheckWAV`, two slots `ErrVoiceBusy`, the key from `voiceKeyFor` per request, `ErrVoiceFailed`; logs only length and host) |
| `voice_settings.go` | Live dictation settings: `VoiceSettings`, `UpdateVoiceSettings` (the `voice` override), `SetVoiceKey`/`DeleteVoiceKey` (sealed `voice_api_key` bound to the endpoint's origin), `voiceKeyFor` (sealed key for this origin, else `api_key_file`), `TestVoice` and `TestVoiceOffline` (one second of silence; doctor) |
| `users.go` | Accounts: `userCache` (account count 3 s, resolved credentials 10 s, cleared on every change), `AccountsEnabled`, `CreateUser` (the first must be an admin), `UpdateUser`, `DeleteUser`, `UserDirectory`, `SignIn` (`DummyVerify` for an unknown name, `ErrSignIn`), `OpenSession`/`SignOut`, `ResolveSession`/`ResolveAPIToken` (last-seen writes every 5 min), the own-account methods (`UpdateOwnProfile` with its name and timezone, `NormalizeTimeZone`, `ChangeOwnPassword`, sessions, `CreateOwnToken`/`RevokeOwnToken`), `RecordOperatorSignIn`; timeline `user.*` and SSE `users.updated`; `SignInWithPassword` (`PasswordSignIn` with the browser's `webauthn.Site`; the key slot opens at the password, then a passkey second factor or `ErrStrongSignIn` unless `InRecovery`), `completeSignIn` (every method's session and `user.signed_in` with `method`), `RecoveryWindow` (24 h on an admin's or the CLI's password), account emails, `ListUsersWithMethods`, `OwnAccount` |
| `operator_token.go` | The operator token: `FirstSignIn` (a start makes the token and its one-time link, again while nobody used it), `SetOperatorToken` (config.toml), `OpenOperatorSession`, `RedeemSignInCode`, `ResolveOperatorSession` (cached 10 s), `EndOperatorSession`, `RotateOperatorToken` (live, with the open secrets key; `ErrConflict` while it is locked) |
| `operator_token_mint.go` | Sign-ins a command makes without the database: `MintSignInCode`, `MintOperatorSession` leave `<data dir>/sign-in/<hash>`, `adoptMinted` moves it into the store on first use |
| `passkeys.go` | Passkeys: `BeginPasskeySignIn`/`FinishPasskeySignIn` (passwordless needs user verification; a second factor presence), `passwordSecondFactor` (`PasskeyElsewhereError` when none is for this RP ID), `BeginPasskeyRegistration`/`FinishPasskeyRegistration`, `checkAssertion` (every check of an answer, `passkeyRefusal`), the own-passkey list, rename and delete; `ErrStrongSignIn`, `ErrPasskeysUnavailable` |
| `key_passkeys.go` | Admins' passkeys that open the secrets key (WebAuthn PRF): `keySlotPasskey` (from `FinishPasskeySignIn`: open a locked key with the passkey's slot, or make it while open), `keySlotNewPasskey` (`AddedPasskey.ConfirmKey`), `BeginKeyPasskey`/`FinishKeyPasskey` (`POST /api/me/secrets-key/passkey*`), `keepPasskeyWayIn`, `slotPasskeys` |
| `oidc_sign_in.go` | Single sign-on: `OIDCStatus`, `BeginOIDC` (state, nonce, PKCE verifier and a browser binding), `FinishOIDC` → `OIDCOutcome` (failure codes `OIDC*`), `oidcAllowed` (domains, groups), `oidcAccount` (identity, verified email, or a new account), link flows, `CleanNext`; the sealed client secret (`SetOIDCClientSecret`, `oidcSecret`); `SignInSettings`/`UpdateSignInSettings` and `checkStrongRequire` (also for `PATCH /api/settings`); `CheckOIDC` |
| `sign_in_flows.go` | `flowStore`: passkey (5 min) and OIDC (10 min) ceremonies in memory, taken once, at most 2000 each (oldest dropped); `signInState`, `oidcClient`/`SetOIDCClient` |
| `secrets_key.go` | The `vault` and the key's lock: `sealer` (by `authMode`: `token_sha256`, accounts without it (`authPasswords`, `openForPasswordsLocked`), plaintext token, off), `UnlockSecrets` (operator token from the API guard; locks a plain key in place, then `keyOpened`; `wrapOperatorToken` for a key opened by a slot from a tokenless file), refused-token memo, `SecretsKey`/`SecretsKeyFor`/`SecretsKeyOffline` status and notes (slot count, `own_slot`, `passwords_only`, `lockable`; `passwordsStatus`), `ErrSecretsLocked`, `maskBlocked`, `applySecretsHolds` (queue) |
| `key_slots.go` | Admins' key slots: `slotAdmin` (enabled admin), `slotHolder` (with a password), `currentSlots` (which slots still belong), `OwnKeySlots`/`OwnPasswordSlot`, `slotTag` (which password hash a slot was made with), `keySlotSignIn` (from `SignIn`: open a locked key with the slot, or add or refresh it while open), `openWithSlot`/`slotOpened` (`secrets.unlocked`), `keyOpened` (kick the queue, prune), `putKeySlot`/`dropKeySlot`/`syncKeySlot` (account changes), `PruneKeySlots`, `UnlockSecretsAs` (`POST /api/me/secrets-key/unlock`); accounts without `token_sha256`: `lockWithPassword` (`secrets.locked`), `retireConfigToken`, `LastKeySlot`/`keepWayIn` (refuse dropping the last password or passkey), `KeySlotTag` |
| `key_offline.go` | Commands run without the server opening a locked key with an admin's password: `OfflineKey` (token, or username and password), `OpenKeyAsAdmin` / `RelockKeyAsAdmin` (the account must be an enabled admin, the password must open its slot; a key that is not locked is refused), `slotError` (plain words, never the password); nothing here writes the key file, timeline or database |
| `tool_rules.go` | What a sandboxed run may do with a tool: `verdictFor` (pure: mode, setting, form), the project's settings (`ConnectionTools`, `RefreshConnectionTools`, `SetConnectionTools`) |
| `tool_gateway.go` | `TaskTools`: the MCP server a sandboxed run talks to, and its links to the real servers (`openLink`, bounds, `sweepTools`, `closeTools`); `Call` checks each one |
| `tool_questions.go` | Questions about a tool or an API connection: a held call, `answeredFor`, what an answer changes |
| `tool_program.go` | An MCP server that is a program, in a sandbox of its own |
| `tool_limit.go` | The memory limit of such a program: its scope in bubblewrap (`prepareToolLimit`, `toolBound`), why it ended (`why`, in a container `containerToolWhy`), the wait before a failing one starts again (`toolHolds`), `sweepToolScopes` |
| `sandbox_connections.go` | What a sandboxed run gets of its connections: the configuration per CLI without a value, `sandboxUnavailable`, `gitSignIn`, API connections (`RequestTaskConnection`, `ReadTaskConnection`) |
| `connections.go` | `ConnectionInput` merge and validation, connection CRUD and project opt-outs (`connection.changed`; opting in needs the connection shared with the project), `connectionReaches`, `connectionsSection` for the context, `prepareConnections` (Claude `--mcp-config` file, OpenCode `OPENCODE_CONFIG` file, Codex `-c` overrides with values in env, API env including Antigravity CLI's, whose MCP connections are skipped as it loads no MCP servers, an ACP agent's left for when its session opens, opt-in tool auto-approval per agent; `connections.loaded`) |
| `run_token.go` | Per-run task-scoped API token: `issueRunToken` (hash on the run row), `RunTokenTask`, `RunTokenPrefix` |
| `registry_logins.go` | Registry login CRUD (`RegistryLoginInput`, `registry_login.changed` without username or password), `registryLoginsFor` (the image build's lookup: a login that reaches the project, opened only when a registry asks for a feature's download or an image of its registry is pulled), `RegistryLoginsOffline` (for `delta-agent container build`) |
| `runners.go` | `/api/runners` CRUD and token rotation (human gates), `GET /api/runners/{id}/limits` (its plan usage), `handleRunnerFolders` (`GET /api/fs?runner_id=`), `GET /api/runner/connect` (runner token only, exempt from operator auth in `guard`: `runnerConnectRequest`; hijacked through `statusWriter.Unwrap`) |
| `secrets.go` | Project, shared and personal secret CRUD (`secret.changed`; `ProjectSecrets`, `ListSharedSecrets`, `ListOwnSecrets`/`CreateOwnSecret`/`UpdateOwnSecret`/`DeleteOwnSecret` for the caller's personal ones; narrowing revokes requests via `closeUnsharedRequests`), `taskOwner`/`creatorOwner` (the account a task acts for, up its creator chain), `effectiveSecrets` (owner's personal, then project, then shared, by name), `reachingSecrets` (masking, every personal one that reaches the project), `TaskSecrets`, `ReadTaskSecret` (`ConsentError`, `personal_secret` for a person who is not the owner, `ErrTaskNotLive`, `secret.used` once per run), `RequestTaskSecret`, `DecideSecretRequest` (approve/deny/revoke, tells an idle agent), `secretsSection` |
| `share.go` | `applyShare`: scope and projects of a connection or shared secret (known projects, at least one when touched) |
| `modules.go` | Feature modules: `projectModules` (global `modules.enabled` with the project's own switches, read cheaply through `store.ProjectModules`), `moduleOn`, `fillProjectModules` (`Project.EnabledModules`), `normalizeProjectModules`, `moduleOffReason`, `heldBlocks` (the status line and timeline row for an artifact, learnings or issue block the tailer left in a reply because its module is off), `replyCaptured`/`markReplyCaptured` (a reply's blocks were handled before). Checked by `composeTaskContext`, `writeArtifactGuides`, `captureSubtasks`, `prepareConnections`, `runSchedule` (`skipModuleOffOccurrence`) and `fireTrigger` (`TriggerSkipModuleOff`) |
| `connection_catalog.go` | `customCatalog`, `loadCustomConnectionCatalog`/`ConnectionCatalogError` (`[connections] catalog_file` parsed at `New`; `serve` fails its start on a missing or invalid file), `ConnectionCatalog` (the `internal/connectors` catalogue plus custom templates and categories, with each method's `agents` and a built-in category's `category_msg`), `findConnectionTemplate`, `CreateConnectionFromTemplate` (renders a method, picks a free default name, creates through `createConnection` with `template` recorded) |
| `learnings.go` | `delta-agent:learnings` capture, accept/dismiss |
| `artifacts.go` | Artifact CRUD and capture from replies (HTML or image bytes; `image_id` copies an upload), each block once (`captureArtifacts`, `waitRunner`); `stampArtifactVersion`, `publishArtifact` |
| `artifact_revisions.go` | Artifact history: `ListArtifactVersions`, `GetArtifactRevision`, `DiffArtifact` (source/text, binary for images), `RestoreArtifact` (new version, `artifact.restored` event) |
| `artifact_refs.go` | Referenced artifacts, `.delta-agent-artifacts/` export (`<id>.html`, or `<id>.png`/`.jpg`/`.gif`/`.webp` for an image), guides, GitHub skills' supporting files (`exportContextSkillFiles` finds them by the path `skillFilesNote` puts in the context) |
| `images.go` | Image upload (sniffed type, 10 MiB), `image_ids` resolution, `.delta-agent-artifacts/images/` export, `## Attached images` list |
| `slash_skills.go` | `/name` slash menu: `TaskSkills` catalog, token rewrite per agent, `## Requested skills` list, library skill export |
| `builtin_skills.go` | 13 seeded platform/artifact skills (incl. `artifact-image`, Codex-only generation) and `builtinSkillVersion` |
| `agent_setup.go` | Old project setups of named agents: read and discard; a new `delta-agent:agents` block is stripped and answered with a status line |
| `subtasks.go` | Subtask protocol section (including the rule against a more expensive model without a need and asking the human first), `delta-agent:subtask` capture, `subtaskInput` (a subtask inherits the parent's kind and, on a Claude account, its account; model/effort from the block or the parent, always the parent's for opencode and agy), parent status lines, `linkDashboardSubtasks` (parent and subtask fields on the dashboard), `linkListSubtasks` (a parent's family on `GET /api/tasks`) |
| `schedules.go` | Schedule CRUD, run-now/pause/resume, preview (`PreviewSchedule`), tick loop and the missed-run policy (`runSchedule`), occurrences a Delta Agent pause holds back (`skipPausedOccurrence`) |
| `pause.go` | The Delta Agent pause and stop-all: immutable `pauseSet` in `o.pauses` (lock-free reads; `pauseMu` serialises changes), boot `loadPauses` (fails closed to a global pause), `pausedFor`/`pauseRefusal`/`PausedError` (read by `admitQueued`, `startTask`, `runSchedule`, `RunScheduleNow`, `fireTrigger`, `captureSubtasks`), `Pause`/`Resume`, `StopAllPreview`/`StopAll` (`stopAllTargets`: starting, running, needs_input, waiting and in-flight starts), the `pause` webhook (`webhookPause`, `pausePayload`) |
| `schedule_blocked.go` | A schedule held behind a live task: the skip streak per skipped occurrence (`skipScheduleOccurrence`), the once-per-task `schedule_blocked` desktop notification and webhook, and `blocked_by_status` on read |
| `schedule_calendar.go` | Schedule cadence rules: `normalizeScheduleCadence`, the calendar's next/previous occurrence across DST (`wallTime`, `calendar.next`), the server zone (`serverZoneName`), first run, due accounting (`accountDue`: on-time vs missed) and preview runs; embeds `time/tzdata` |
| `triggers.go` | Inbound trigger CRUD, fire evaluation (idempotency, guards), task or triage-issue creation |
| `automation_done.go` | Automation tasks close themselves: `automationOriginOf` (schedule/trigger, or through `created_by_task_id`), the `## Unattended run` context section, the 15 s loop (`closeAutomationTasks` → `closeAutomationTask`: grace, checks, unfinished subtasks, unattended attempt, rubric hold), the one follow-up issue for failed checks and unmerged worktree work, the Issues-off hold that keeps such a task in review instead (`issuesOffState`, `issuesOffHeldStatus`), and `closesItself` for the review notification |
| `issues.go` | Issue CRUD, identifiers, rank moves, triage accept/dismiss, `StartIssue`, task links, saved views, the follow loop (`noteTaskChanged` → `SyncIssues`), `delta-agent:issue` capture, `## Work tracking` section |
| `issue_comments.go` | Issue comments mirrored with the tracker: `AddIssueComment`, `pullComments` (comment cursor), `pullIssueComments` (history of a newly linked issue), `pushComments`/`pushPendingComments` |
| `issue_tracker.go` | External tracker: settings, token from a named secret or the gh/glab login, three-way sync against `external_snapshot` (`applyRemote`, `pullIssue`, `pushIssue`), import/export, the push queue (`noteIssueTracker` → `FlushIssueTrackers`) and the 5-minute pull loop |
| `issue_tracker_mask.go` | `maskingTracker`: the client `trackerClient` returns, masking titles, bodies and comments both ways, so stored snapshots and pushes hold masked text and compare equal; `trackerMasker` |
| `issue_tracker_images.go` | `trackerBody`: the description of an `agent_thread` issue as the tracker gets it, images as links and diagrams as source; `onlyReflowed` keeps Linear's restyled copy from replacing the original |
| `templates.go` | Task templates |
| `search.go` | Project-scoped search over tasks, messages, artifacts, skills and memories |
| `webhooks.go` | Outbound task notifications (`notifyWebhook`, `notifyNewDialog`, `taskOutbound` with the pending dialog's question, masked by `maskDialog`), their dedupe (`claimNotice`; needs_input once per question, one record per `noticeScope` (channels, desktop): `dialogNoticeKey`, `awaitNoticeDialog`, `forgetDialogNotices`, `newDialogLocked`), the delivery log and retry loop (`webhookRunner`, `startWebhookLoop`, `attemptWebhook`, `deliver` per format, `postJSON`, `postNtfy`, `webhookRetryDelay`, `sanitizeWebhookError`), `ListWebhookDeliveries`, `RedeliverWebhook`, `TestWebhook`, `WebhookDestinationViews` |
| `notify_message.go` | Channel-neutral `notice`/`outbound` and its renderers: slack, discord, teams, ntfy, email, Web Push (`pushMessage`, with `quickAnswers`: the answer buttons of a simple approval); `digestOutbound` for held notifications |
| `notify_channels.go` | `notifyChannel` (a destination or a push device, with its owner and the quiet hours it follows), `channelsFor`, `dispatch` (project filter, the task audience for a personal device, quiet hours and digest holds, first attempt), `releaseDueHolds`/`releaseChannel`, `HeldNotifications` and `ReleaseHeld` (per `Person`) |
| `notify_people.go` | Each person's notifications: `Person` (`sees`, `manages`; the zero value is the operator), the people cache (`refreshNotifyPeople`, `freshNotifyPeople` once it is 10 s old, `notifyPerson`, `personRef`, `notifyPeopleChanged`), `audienceFor`/`taskAudience` (the task's owner through `taskOwner`, its watchers) and `why`/`reaches`, `NotifyPrefs`/`UpdateNotifyPrefs`, `DesktopAlertFor` (a signed-in tab's alert: muted, not yours, their quiet hours), `TaskWatchers`/`WatchTask` |
| `waiting.go` | `WaitingOn` (`GET /api/waiting`): needs-input and review tasks that concern a person (`ownerMemo`, the audience's `why`), oldest first, and the open issues assigned to them by priority; a person limited to some projects gets only theirs. `waitingReader` is shared with the tray |
| `notifications.go` | `NotificationsFor` (`GET /api/notifications`): the notification tray, computed from what waits in every project the person reaches (needs input, failed in the last 7 days, bake-offs ready, review), with what they read; `MarkNotificationsRead` |
| `desktop_owner.go` | `InvokingTask` and `muteForeignDesktop`: a server that a task of another Delta Agent started raises no desktop popup |
| `project_access.go` | Project membership: `LimitedAccount`, `AccountProjectRole` (the account's role, or its grant capped by it, in one project), `NewAccountProjects` and `ChangeAccountProjects` (the projects of a new or changed account, for the API and `delta-agent user`), `NoteAccountProjects` (its part of `user.changed`), `checkProjectGrants` (each grant an existing project, once, viewer or operator, never above the account), `RowProject` (`RowTask`, `RowArtifact`, … for the guard), `IssueProject` (an issue reference resolved as the handlers resolve it); the audience's project in `notify_people.go` uses them |
| `project_scope.go` | Project scoping inside request bodies: `sameProject` (an unfiled row is never shared, for every caller), `callerReachesProject` (the account's grants or an agent's task project), `checkCallerRepoPath` (a limited caller's `repo_path` is the project's folder, below it or its worktrees), `projectWorktreePaths` (recorded run/start-target paths and worktree-root task folders), `repoPathInAnotherProject` (early refusal before permission gates) |
| `notify_email.go` | SMTP transport: `sendEmail` (smtps or STARTTLS, required off loopback; AUTH PLAIN), `buildEmail` |
| `push.go` | Web Push: device and people cache (`pushState`), VAPID key (`pushKey`, `vapidAuthorization`), RFC 8291 `encryptPush`, `sendPush`, and per `Person`: `PushInfo` (owner, `mine`), `SubscribePush` (owned by the caller; another person's endpoint starts a fresh device), `UpdatePushDevice`, `DeletePushDevice`, `TestPushDevice` (`visibleDevice`: their own, or any for an admin or the operator) |
| `notify.go` | herdr desktop notifications (`notifyTask`; needs_input once per question of a run through `alertQuestion` and `claimQuestion`, which also publishes `task.question`, the in-tab alert's cue; review only when `reviewIsNews`, and review and failed publish `task.alert`); `desktopAlertAt` (server alerts, the `[notifications.desktop]` project filter, quiet hours) decides every herdr popup and `DesktopAlert` (`GET /api/notifications/desktop`) answers the in-tab alert |
| `usage_backfill.go` | `PlanClaudeUsageBackfill` (recount each ended Claude run's log up to its `ended_at` at the task's `pricingProviderForRun`, cost included: the exit record's plus the list price of calls after it, or of every call without one, with a non-Anthropic provider's exit tokens repriced; skip a gone or rewritten log; `repairLaterUsage` lowers an earlier attempt whose stored usage and record cost are exactly the shared log as of a later attempt) and `ApplyUsageBackfill` (`SetRunUsage`); used by `doctor --fix-usage`, which skips a runner's run (`recountClaudeRun`); `recountClaudeRunWith` takes the counter (`claudeLogCount`) |
| `run_context.go` | A run's context figures beside its usage: `usageReport` (what `recordUsage`/`storeUsage` store), `contextSince` (a resumed run counts from its start), `PlanContextBackfill`/`ApplyContextBackfill` for `doctor --fix-usage` |
| `cost_backfill.go` | `PlanCostBackfill`: prices each ended Codex/OpenCode run stored without a cost from its log up to its `ended_at` (`CodexLogUsageWithProvider` at the task's provider, `OpenCodeLogCost`), fills a Codex run's model, skips a gone log or a model without a list price (`modelListed`); written by `ApplyUsageBackfill` |
| `trim_output.go` | The tool output trim (`[storage] trim_tool_output_days`), run by the retention loop after each retention pass and on a live change (`trimKick`): pages finished tasks (`store.TrimTasks`), cuts each one's long tool results in bounded pieces (`trimChunk`, `trimCut`: image blocks to placeholders first, then first and last KiB, whole characters, `server.message.outputTrimmed` note), records `task.output_trimmed`, marks the task, pausing after each piece for at least as long as it held the connection (`pacePause`), then merges the message search index in bounded steps (`mergeMessageSearch`, shared with image cleanup) |
| `retention.go` | Boot + daily retention loop (which also runs the tool output trim), also woken by a live `retention_days` change; audits a whole committed batch before each task's wrapper folder and scratchpad cleanup; `Close` cancels it and waits up to 10 s for that audit, and cleanup is skipped after cancellation; after the boot and daily passes, whatever `retention_days` is, `sweepTaskScopeDirs`; `retentionWorktreeExists` asks a runner task's runner |
| `taskcgroup.go` | Task memory without a systemd user manager: `taskBoundOn` (systemd scope, else `probeTaskBound`, which runs `taskBoundProbeScript` on the machine through `h.run`: `cgroup <folder>` when the tasks folder beside the probe's own cgroup hands memory to its children and both it and the parent's `cgroup.procs` are writable, `ranks` where `/proc` and awk are, `parseTaskBound`), `TaskBoundWithoutSystemd` (doctor), `taskOwnWrapperScript` (nested call by `DELTA_AGENT_TASK_WRAPPED` or a run's cgroup; `taskCgroupMake` with `taskCgroupLimits` in bytes; the keeper with `keeperMode`, in a session of its own through `setsid` when it removes the cgroup; join, or remove and rank by tree), `sweepTaskCgroupsOn` (empty `delta-agent-task-`/`delta-agent-check-` cgroups older than a minute, from `sweepTaskScopeDirs`) |
| `taskscope_cleanup.go` | A deleted task's wrapper folder: `removeTaskScopeDir` (this machine's `<data dir>/task-scope/<task>` through an `os.Root`, only when the folder name is the id; called by `DeleteTaskAs`, retention and `DeleteSampleProject`), `removeRunnerTaskScopeDirs` (the same on each connected runner `scopeRunners` names, the task's and its runs'; a `failed` set skips a runner that failed once in a pass), `sweepTaskScopeDirs` (this machine and every connected runner: lists the folders, then `unownedScopeDirs` reads `store.TaskIDs` and picks every folder no task's `fsSafe` id names, whose name `fsSafe` keeps and whose task has no scope left (`tasksWithScope`)), `sweepConnectedRunnerTaskScope` (one runner, from `ConnectRunner`) |
| `worktree.go` | `TaskDiff` (worktree or snapshot mode), merge/cleanup/follow-up orchestration; `taskWantsWorktree` (forced for bake-off contenders); `mergeTask` (worktree or shared-checkout branch, optional base) with rivals excluded from the live-run check; `CleanupTask` refuses another task's live run in the worktree on the same machine or a queued/starting task continuing it, force or not |
| `branches.go` | Task branch resolution (`taskBranch`, `taskMergeBase`, `TaskBranch`, on the task's machine through `taskGit`), `run.checkout_branch` recording (`recordCheckoutBranch`, `refreshCheckoutBranch`), the Branches page (`ProjectBranches`, `MergeBranch`, `BranchPullRequestTarget`, `OpenBranchPullRequest`, `CleanupBranch`; per machine: `projectRepos` builds a `branchScope` of `branchRepo`s keyed by `repoKey(runner, path)`, `projectRepo` resolves an action's row, each row's git through `machineGit`) and the merge guard (`liveRunsIn`, `mergeGuard`, per machine) |
| `task_git.go` | `taskGit`: git and gh/glab/az on a task's machine, here through `internal/worktree` or on its runner through runnerapi's review operations (`MainCheckout`, `CheckedOutBranch`, `DefaultBranch`, `Checkouts`, `BranchStatus`, `MergeInto` with the runner's live folders as `Busy`, `PullRequestTarget`, `OpenPullRequest`, `findRequest`); the branch operations (`ListBranches`, `UnmergedCommits`, `DeleteBranch`, `RemoveCheckout`, `CheckoutState`, `Toplevel`, `SwitchBranch`, `BranchUpstream`, `FetchUpstream`, `FastForward`, `Status`) and `machineGit` (a machine's git for the Branches page and the project checkout); start targets add `MergeBase`, `CreateOnBranch` and `startTargetGit` (a start target's machine, `start-target-1` on a runner); `reviewRunner`/`branchRunner` (offline, or too old: `runner_unsupported`); `liveDirs`/`countLiveIn` |
| `branch_cleanup_merged.go` | The Branches page's "Clean up all" (`CleanupMergedBranches`): which merged rows it may clean (`mergedCleanupBlock`, `liveBranchRuns` keyed per machine by `liveBranchKey`) |
| `bake_off.go` | Bake-offs: `CreateBakeOff` (via `prepareTask`/`announceTask` in `tasks.go`), `GetBakeOff` (comparison columns: usage, durations, diff stats, final reply), `KeepBakeOff` (keep one or explicitly close with `close: true`) + `discardContender`, `withBakeOffRivals` (issue link propagation), `noteContenderDeleted` |
| `bake_off_ready.go` | A bake-off outside its comparison: `bakeOffProgress` (running, ready, kept, closed and a status per contender), `openBakeOffs` (dashboard, Waiting on me), `SyncBakeOffs` and its loop (announce once), `bakeOffAudience`, the `bake_off_ready` payloads |
| `changes.go` | Shared-checkout snapshot diff, `snapshotBase`, file attribution from tool calls (`markTouched`) |
| `pullrequest.go` | `OpenPullRequest` (human gate): preconditions (`requestBranch`), push + `gh pr create` / `glab mr create` / `az repos pr create` on the task's machine (`taskGit`), `run.pr_url`, `pr.opened` event |
| `prlookup.go` | Requests opened outside Delta Agent: `lookupPullRequest` (after a settled turn and from the page listing; per-task gap, 2 at once, `prLookupWG` drained on Close), `findTaskRequest` (records via `SetRunPRURLIfEmpty`, `pr.found` event), `lookupProjectRequests` |
| `pullrequests.go` | The Pull requests page: `PullRequests` (recorded requests grouped per URL with their tasks, `pullRequestEntries`), `PullRequestStatuses` (`requestStatusReads`: a runner task's request on its runner, this server's CLI when the runner's is unusable or the runner away), and `prStatusCache` (per-URL reuse window, `resting` for the merge loop when reads keep failing, shared in-flight reads, batches per provider call, 3 at once, reads that outlive the caller) |
| `sweep.go` | Detect vanished/incorrect agents without a lifecycle event (`failMissingPane`: `agent_exited`, or `agent_oom_killed` from `agent_oom.go` for local runs); hands the live runs to `trackAgents`, `watchAgentServers`, `watchMemory` and `watchSlices`; each tick then runs `replaceStaleHost` |
| `outbound_health.go` | Settings › Health's outbound checks (`OutboundChecks`): each webhook destination's last finished delivery (failed → warn with the sanitized error), push devices whose last push failed after their last success, each enabled issue tracker's last sync; reads stored results, sends nothing. Also `Config`, `RuntimeClient` and `PublishHealth` in `orchestrator.go` serve the checks |
| `runtime_problem.go` | `herdrProblem` names a herdr that is missing or too old in `HerdrHealth` (`problem`, hint, `install_url`, `switch_to`), `herdrUnusable` gives a waiting start that reason, `HerdrMissing` for doctor |
| `host_build.go` | `hostBuild` (the host's build against `Deps.Build`, for `Health`), `replaceStaleHost` (an `older` host that reports its build, started before this server, with no workspace and no live, starting or admitted task: hold starts with the backend-switch flag, `RetireHost`, `awaitNewHost` starts the next one through `ensureHost`) |
| `runners.go` | Remote runner registry: `CreateRunner` (one-time `plr_` token, SHA-256 stored), `UpdateRunner`, `RotateRunnerToken` (disconnects), `DeleteRunner`, `AuthenticateRunner`, `runnerView` (live state, task counts, version mismatch); `RunnerOfflineError`/`RunnerUnsupportedError` (409 `runner_offline`/`runner_unsupported`) |
| `runner_conn.go` | A connected runner: `ConnectRunner` (tunnel peer, `/v1/info`, a reconnecting herdr client over tunnel streams, the event stream reader), `watchRunner`, `runnerEvents` (scoped status events into `onAgentStatus`), `reconcileRunner` (attach live runs, end lost ones, close orphans; then `recoverRunnerTranscripts`), `sweepConnectedRunnerTaskScope` (wrapper folders of tasks deleted while it was away), `runnerAgents` for the sweep; `runnerConn.call`/`callWithin` |
| `runner_events.go` | The runner's event stream: `runnerEventStream` (one long `GET /v1/events` per connection of a runner with `events-1`, opened again with backoff), `readRunnerEvents` (one JSON event a line), `onRunnerEvent` (`container.egress_blocked` through `noteRunnerEgressBlocked` for that runner's own runs; the shared gateway's to the log) |
| `runtime_router.go` | `runtimeRouter`, what `client()` returns: routes each terminal call to this machine's client (`local()`) or a runner's by the `<runner id>/` prefix of the id it names, scoping ids in answers (`runnerScoped`, `splitRunnerScoped`, `scopeAgent`); an offline runner is `RunnerOfflineError` |
| `runner_start.go` | Starting on a runner: `refuseRunnerStart` (a start target without its checkout on a runner without `start-target-1`; containers, the agent user, OpenCode model choice and unheld Claude accounts only on a runner of an older build), `launchHost` (the machine a run is prepared on; `legacy` for a runner without `machine-1`), `runnerMachine`, `waitRuntimeReady`, `prepareRunnerTaskWorktree`, `runnerStartSkips` (older runners only), `taskPlacement` (runner or pool from the request, parent or project), `runnerRepo` (the folder there) and `poolRepo` (the folder on every runner of a pool, `~` kept) for task creation |
| `task_move.go` | Moving a stopped, failed or done task to another machine: `MoveTask` (checks, then `moveTask` and a fresh start), `carryBranch` (bundle where it is, import where it goes, through `runnerConn.download`/`upload`), `removeMovedCheckout`, shared `handoffTurns`/`writeHandoffTurns`, `renderHandoff` and `renderSwitchHandoff` (the conversation so far, newest kept), `moveHandoff` and `runDeliveryPrompt` (the brief plus it), `MoveSourceAwayError`, `MoveStartError` |
| `host.go` | `host`: one machine a run's launch is prepared on, this one (`localHost`, through the existing test seams) or a runner (its machine operations): `run`/`combined` (argv-only commands), `stat`, `readFile`, `writeFile`, `mkdirAll`, `readDir`, `remove`, `symlink`, `lookupUser`, `lookPath`, `lookAgentBinary` (never a run's wrapper), `rebase` (a path under the server's data directory or home onto the runner's), `facts`-backed `homeDir`/`getenv`/`uid` |
| `runner_sandbox.go` | Which sandbox a runner can start: `askRunnerSandbox` (its `sandbox/report`, kept a minute), `refuseRunnerEngine` (in every start), `cannotIsolate` (a pool passes over it), `runnerSandboxView` (its card), `RunnerSandboxChecks` (Settings › Health). `internal/runner/sandbox_report.go` answers |
| `runner_container.go` | Container isolation on a runner: `runnerContainerPolicy` (the server's `[container]`/`[task_scope]` as sent), `prepareRunnerContainerScope` (the runner prepares, the server writes the wrapper there), `ensureRunnerContainerImage` (check, timeline, build with `runnerRegistryCredentials`), the sandbox and gateway probes (a relay-transport run, `RunnerRelay`, probed every start), `admitRunnerGatewayToken`, `removeRunnerRunContainer`, `sweepRunnerContainers` (ended runs' containers and gateways, never a `platform-gw-` relay, reopening live ones, `noteRunnerEgressBlocked` with host and reason clipped); the policy's `OpenListener` (this server takes no token) |
| `runner_pool.go` | Runner labels (`cleanRunnerLabels`) and pools: `placePooled`/`placePooledGated` (each pooled candidate's runners: label, agent, folder via `runnerFolder`, usage, memory pressure; the usage or memory pool hold), `pickRunner` (most free slots, used by `admitQueued`), `placeAdmitted` (persist before the start, `runner.placed`), `placeForStart` (manual start, never held by memory pressure), `poolWarning`; per-runner plan usage (`runnerUsageSource` over `runnerapi.PathLimits`, `usageSnapshotFor`, `RunnerLimits`); runner folders for runner-only projects (`ListRunnerFolders`, the probe cache, `forgetRunnerProbes`) |
| `runner_files.go` | Files and git through a runner: `writeWorkdir` (stage here, `files/write` there), `stageRunnerFile`, `pathExistsFor`, `snapshotFor`, `checkedOutBranchFor`, `prepareRunnerWorktree`, `removeRunnerWorktree`, `removeRunnerTaskWorktree` (task Clean up; a worktree a start target continued outside the runner's folder goes through `RemoveCheckout`), `runnerDiff`, `runnerGitError` (`not_found`, `busy`; worktree and projectfs errors unwrap on their own) |
| `runner_transcript.go` | `remoteSource`: a runner-side transcript handle as a `transcript.Source` (reopened on `unknown_handle`, silent while the runner is away), `openRunnerTranscript`, `locateRunnerLogs` (the home and Claude account folder the runner reads under) |
| `agent_server.go` | OpenCode server watch: `watchAgentServers` takes one look a pass, `lookAgentServer` here (`agentproc.LookServer`: the TUI kept by pid or found through `pane.process_info`, its server among `/proc/<pid>/task/*/children`) or `lookRunnerAgentServer` on a runner (`agent/server`, the pane's processes only on `NeedPane`; none from an older runner), then `judgeAgentServer` (seen then missing for `agentServerLostAfter`, or the `prompt.OpenCodeServerLost` notice for `agentServerScreenLostAfter`); `checkAgentServer` is both for this machine; `failServerLost` (`agent.server_lost`, `failed`/`agent_server_lost`, workspace closed); `paneProbe` and `serverProbe` replace the runtime in tests |
| `agent_oom.go` | OOM-killed local agent: `trackAgents` (each live local run's agent pid via `agentproc.FindAgent`, `agentProc`), `agentOOMKilled` from `failMissingPane` (`readKernelOOMLog` via `journalctl -k`, `parseOOMKills` pairs `oom-kill:` with `Killed process`, `matchAgentOOMKill` by recorded pid or rank fallback), `agentOOMKill.detail`/`payload` (`agent_oom_killed: …`, `agent.oom_killed`); remote runners skipped; `kernelLog` replaces journalctl in tests, sanitized fixtures in `testdata/oom/` |
| `memory_held.go` | A run held at `memory_high`: `watchMemory` (each sweep, every live run), `lookRunMemory` (the run's scope by unit name through the pane's processes, then by path; gives up after `memoryScopeMisses`), `memoryWatch.judge` (over the limit, throttled and waiting for memory for `memoryHeldAfter`), then `memory.high` lifted, `memory.held`/`memory.killed` and their status lines; `memoryMachineOf` is this machine (`agentproc`) or a runner with `scope-memory-1`. `TestLiveMemoryHeld` (`MEMORY_HELD_LIVE=1`) runs a hog in a real scope |
| `taskslice.go` | All runs together: `applySliceLimit` sets `[task_scope] slice_memory_high` on the task slice (`systemctl --user set-property --runtime`, bytes; a share from the machine's `/proc/meminfo`) at each scoped start (`applySliceLimitAt` in `prepareTaskScopeOn`) and once per server start from the sweep; `watchSlices` reads the slice of each machine whose runs `watchMemory` found in it (`memory.events.local`), and a slice held for `memoryHeldAfter` (`heldClock`, shared with `memory_held.go`) gets `MemoryHigh=infinity`, `memory.slice_held` and a status line on its running tasks |
| `queue_memory.go` | `[queue] hold_above_memory_pressure`: `memoryGatesFor`/`memoryGates` (this server's `/proc/pressure/memory` some avg10 and each connected runner's `runnerapi.PathPressure`, read once per machine per pass; older/away/unavailable runners fail open), `memoryHold` (names the runner for a runner's task), `memoryHoldExtra`, `applyMemoryHolds` (hold what the gates kept from a slot, release the rest: `memory_pressure_eased`, `no_slot`); pooled tasks' memory holds live in `placePooledGated`/`poolMemoryHold` |
| `scope_leftovers.go` | What ended runs left in their scopes: `startLeftoverSweep` (after each sweep, one pass at a time), `sweepLeftoversOn` (a machine's `delta-agent-task-*.scope` cgroups, `scopeRunOver`, `ownsScope`, then `endScopeOn`: `agentproc.EndScope` here or `scope/end` on a runner with `scope-end-1`), `reportLeftovers` (`run.leftovers` and its status line; what stays is said once), `scopeFolderOn` (the slice's cgroup from `systemctl --user show`, or Delta Agent's own tasks folder; kept per connection), `markScope`/`scopeMark` (written by `prepareTaskScopeOn`), `tasksWithScope` (a deleted task's wrapper folder waits for it). `TestLiveLeftovers` (`LEFTOVERS_LIVE=1`) leaves processes in real scopes |
| `claude_accounts.go` | Extra Claude accounts (`CLAUDE_CONFIG_DIR`, or empty `config_dir` for a config-less account that runs only through a held sign-in); several accounts may share one config directory (migration 0090) when each uses a stored sign-in |
| `agent_accounts.go` | Agent accounts and their default platform, model and effort: `ListAgentAccounts` (every enabled account in order with its enabled platforms and effective default, falling back when a stored default is no longer enabled), `SetAgentAccountDefault` (validates the account, platform and model, stores them, publishes `settings.updated`), `accountModelDefault` and `applyAccountModelDefault` (what a new task, schedule or trigger takes from them) |
| `billing.go` | Billing modes: `ListAgentBilling` (paying plans with mode and the subscription the usage reading reports, including Antigravity CLI while `agy` is configured), `SetAgentBilling` (validates, kicks the queue), `billingAccount`/`billingModes`/`taskBilling`/`runBilling` (the mode the plan paying for a task's model is billed under, handed to `costHold`) |
| `agent_logins.go` | Sign-ins Delta Agent holds: `ListAgentLogins` (each account and, per runtime, where its runs sign in: `loginRuntimes`, with the host Antigravity CLI's `agy login --status` answer and unprobed container/agent-user rows), `SetAgentLogin`/`DeleteAgentLogin` (sealed, shape-checked by `agentLoginValue`, never a setup token, timeline `agent_login.changed` without the value), `heldClaudeMethods` (each Claude account's held method), `heldLoginValues` (the masker), `runAgentLogin` (the start's env and `--settings` for the run's account; an unopenable one fails the start), `withClaudeSettings` (merges into the last `--settings` object), `claudeRunConfigFile` + `seedClaudeOnboarding` (`hasCompletedOnboarding` in the run's `.claude.json`) |
| `opencode_providers.go` | OpenCode model providers whose API key Delta Agent can hold (`opencodeProviders`: Mistral, `MISTRAL_API_KEY`; Google Gemini, `GOOGLE_GENERATIVE_AI_API_KEY`), as the `opencode` account named by the provider id; `runOpenCodeLogins` (every OpenCode run gets each held key; an unopenable one fails the start, and so does a `mistral/…` or `google/…` task where the runtime's OpenCode stores its own credential for that held provider, `opencodeOwnCredential`), `opencodeModelProviders` (the providers a task may pick a model from, with `opencodeSignInProviders`: OpenAI on OpenCode's own ChatGPT sign-in, and `opencodeClaudeAgent`: Claude Agent, a Claude plan through the runtime's Claude Code, which puts the task on a Claude account, `runsOnClaudeAccount` in `claude_accounts.go`; `claudeAgentConnected` checks OpenCode's connection on this machine and on runners with `FeatureOpenCodeCredential`), `heldOpenCodeProviders` (for the model menu) |
| `agent_providers.go` | Claude Code and Codex on another subscription's models: `agentProviders` (OpenCode Go: Anthropic and Responses endpoints, model list, Codex provider id, key variable), the key held as kind `opencode`, account `opencode-go`; `agentProviderModel` (`opencode-go/<model>` on claude or codex), `runProviderLogin`/`providerLogin` (the run's env: base URL, token, blanked Anthropic credentials, pinned alias models; Codex's key variable; fails without a key), `codexProviderArgs`, `providerModels` (the public model list, cached), `addProviderModels` (claude and codex menus, while `agents.other_models` lists the agent; each option names its `plan`), `providerModelWindow` (Codex's `model_context_window`), `planAccount`/`billingAccount`/`planName` (the paying plan of a task's model and its display name: OpenCode Go, Mistral, Google Gemini, ChatGPT, Claude or Antigravity CLI) and `pricingProviderForTask*`/`pricingProviderForRun` (opencode-go prices for Claude Code and Codex runs on Go models) |
| `shell_override.go` | `clearShellOverride`: before a Claude `agent.start`, reads the pane's shell (`paneShell`) and types `shellOverrideLine` so a `claude` alias/function cannot replace the binary |
| `claude_account_probe.go` | Wrong-account detection: `findClaudeLogElsewhere` (log under another account's directory, tailed from there), `watchClaudeOwner` (log's `session-owner` vs the selected dir's `oauthAccount`), `warnClaudeAccountMismatch` (`claude.account_mismatch` event + conversation notice); both warnings skip a task whose Claude account has a held sign-in |
| `claude_login_identity.go` | Which account a Claude config directory is signed in to, read from its `.claude.json`/`.credentials.json`; asks Anthropic nothing |
| `claude_home_accounts.go` | An added Claude account's own folder in a container's, the agent user's or the sandbox's Claude home (`ClaudeHomeLoginScript`, `claudeHomeAccountEnv`), the sign-in command per runtime (`claudeLoginCommandIn`), and `adoptClaudeFolder` (a task of a config-less account takes the folder the account got later, with its conversations) |
| `claude_token_retirement.go` | The end of stored setup tokens: `claudeTokenPass` (boot and daily: sets the end, deletes), `claudeTokenRemoved`, `claudeTokenOnRunner` (only an own machine gets one) |
| `admin.go` | Backup/export/counts/health helpers; `BackupNow` (writes compressed, prunes manual copies), `ListBackups` (schedule and next run included), `OpenBackup` and `DeleteBackup` (a bare `.db`, `.db.gz` or `.db.zst` name through `os.OpenRoot` on the backup dir, never the live database) |
| `backups.go` | Scheduled-backup loop (`StartBackups`, `backupLoop`, `runScheduledBackups`): daily and first-of-week weekly compressed copies, catch-up after a late start, pruning, `Close` waits bounded |

Tests for this package sit next to the files (`*_test.go`) and use a temporary
SQLite database plus fake herdr clients.

### `internal/transcript`

| File | Contents |
| --- | --- |
| `transcript.go` | `Registry`, `RunRef`, `Source`, `BacklogReader` (a capped Read left records unread), adapters, `NewRegistry`, `For`, `Native`, `Capabilities` |
| `images.go` | Image blocks in transcripts become short text placeholders (`[image: PNG, 345 KB]`, media type and base64-decoded size) instead of storing base64 pixels; `ReplaceImageBlocks` does the same to a stored JSON message content (the one-time cleanup's transform), recognizing Claude `image.source`, Codex `input_image`/`image_url`, OpenCode `file`/upload shapes and MCP image blocks |
| `claude.go` | Claude Code JSONL adapter + log detection (`~/.claude/projects`, `CLAUDE_CONFIG_DIR`); image blocks in tool results and message content become placeholders |
| `claude_owner.go` | `ClaudeSessionOwner`: the log's first `session-owner` account id |
| `codex.go` | Codex rollout JSONL adapter + detection (`CodexDir`: `$CODEX_HOME/sessions` for this process's own home, else `<home>/.codex/sessions`); `FindCodexSessionByPrompt` matches a session-less run (built-in host, no SessionStart hook) to its rollout by cwd and brief; `input_image` blocks become placeholders in message and tool output text |
| `opencode.go` | OpenCode SQLite adapter (read-only) + detection; legacy tables; tool attachments and file parts become image placeholders |
| `agy.go` | Antigravity CLI JSONL adapter + detection (`~/.gemini/antigravity-cli/brain/<conversation-id>/.system_generated/logs/transcript_full.jsonl`, falling back to `transcript.jsonl`); `FindAgySessionByPrompt` matches a session-less run by its first user prompt, time window and workspace; user prompt envelope/metadata cleanup, planner responses (thinking, text, tool calls), sequential tool-result pairing, rotation handling, per-call token usage, `models.dev` list-price costing (`AgyPrice`, `AgyLogUsage`) and context tally |
| `opencode_credentials.go` | `OpenCodeCredentialStored`: whether OpenCode in a home stores a credential of its own for a provider (a `credential` row, or a legacy `auth.json` key; never a value) |
| `opencode_v2.go` | OpenCode 2.3 `session_v2`/`session_message` reader (2.4 `session_part` items merged back into each row), `FindOpenCodeSessionByPrompt`; user upload files and assistant/tool `file` image blocks become placeholders |
| `pending.go` | `PendingCommands`: the shell calls of a run's current turn that may still wait for an approval (Claude `tool_use` without a result, Codex `exec_command` calls and code-mode scripts read strictly by `codexScriptCommand`, OpenCode pending or running shell items), each with its logged command or `Unknown`; `readOpenCodeSession`/`opencodeOpenItems` (the open tool items of an OpenCode session's current turn) |
| `open_calls.go` | `OpenCalls`: the tool calls of a run's current turn without a result, for every built-in agent, with `Question` set for a tool that waits for the person (`questionTools`; `AsksPerson`) |
| `last_turn.go` | `LastTurn`: how the last turn of an OpenCode run ended (`TurnEnd`: its `idle` row's outcome and error), for `turn.settled` |
| `pending_tools.go` | `PendingTools`: the open tool calls of an OpenCode run and its working subagents (`opencodeWorkingSessions`, bounded by `maxPendingSessions`/`maxSessionDepth`), a Code Mode `execute` script read strictly by `opencodeScriptCalls`/`parseToolsCall` into `server`/`tool` (`Unknown` for anything not a plain static call), a direct item by its joined name (`Direct`, with its session's `Dir`); `SplitOpenCodeTool` splits such a name by the configured MCP servers; `underscoredName` (OpenCode's and Claude's spelling of a name in a tool's name) |
| `claude_tools.go` | `ClaudePendingTools`: the MCP calls a Claude run's PreToolUse hook recorded (`claudeToolRecord`, at most `maxClaudeRecords`, each at most `maxClaudeRecord`), open until their `tool_result` is in the session's log or the subagent's (`claudeLogResults`), split by `claudeToolCall` with the record's server; `Done` lists ended or other-session records, `ErrNoToolRecords` a run without any; `ClaudeToolName` |
| `context_usage.go` | `contextTally`: a run's context figures (`model.RunContext`) from each main-conversation call's prompt and the log's compactions, from `RunRef.Since` on; cache rewrites are warm calls more than half uncached |
| `codex_usage.go` | `codexUsageTally`: newest `token_count` totals plus a cost summed per call (total increase priced at the `turn_context` model, tiered by `last_token_usage`), scanned incrementally from the start of the rollout; `CodexPrice` maps Delta Agent's `platform-opencode-go`/`opencode-go` provider to `opencode-go` with no OpenAI fallback, while an unknown other provider falls back to `openai`; `CodexLogUsage`/`CodexLogUsageWithProvider` count once, optionally up to a cutoff; the newest call's `last_token_usage` input and time are `Usage.Last` |
| `opencode_usage.go` | `opencodeUsageTally` folds completed assistant messages and compaction summaries (2.3 `session_message` by seq, legacy `message` by time/id), counts context and prices messages OpenCode recorded at zero (a `claude-agent` alias at the model `OpenCodeClaudeAgentModels` reads from OpenCode's kv catalog). `OpenCodeLogCost` and `OpenCodeLogContext` reuse the fold for backfill |
| `background.go` | `BackgroundReader`, `backgroundTracker` (running background jobs per source) |
| `claude_background.go` | Claude background shells, `Monitor`, async agents, `<task-notification>` endings |
| `claude_turn.go` | Claude Code text deltas, private turn usage and the capability check: the init frame must advertise exactly the given `ClaudeTools`, else `ErrClaudeSurface` |
| `codex_turn.go` | `CodexChat.Write`: one reply over the JSON-RPC of `codex app-server`, in a thread that must confirm its isolation, else `ErrCodexSurface`; its tool calls, text deltas, and usage priced per call without counting a repeated total |
| `claude_stream_usage.go` | `claudeStreamCalls`: usage and list-price cost of a stream that broke off before its result |
| `claude_search.go` | `ReadClaudeSearch`: the stream of a web search step (only `WebSearch` allowed): queries, results and the reply, kept when it breaks off |
| `claude_usage.go` | `claudeUsageTally`: session token totals, one count per API call (message id) across the main log and `<session>/subagents/*.jsonl`, scanned incrementally, raised to the newest `cost-state` exit record plus the calls after it; cost is that record's plus each later call's list price (`claudeCallCost`: per call model, prompt tier, one-hour cache writes at twice input), or every call's before a record; for a non-Anthropic provider (opencode-go) calls and the record's per-model tokens are priced at that provider; `ClaudeLogUsage`/`ClaudeLogUsageWithProvider` count and price a log once, optionally up to a cutoff time, and also return the record's own raw cost; `noteMain`/`lastCall` keep the newest main-log call (prompt, time) and the cache lifetime its 1h/5m writes show |
| `codex_background.go` | Codex unified-exec sessions, code-mode `exec` script steps |
| `opencode_background.go` | OpenCode `shell` parts with `metadata.shellID` |
| `agy_background.go` | Antigravity CLI background `run_command`, `schedule` timers/crons, `run_workflow` and `invoke_subagent` |
| `agy_denied.go` | Leaves out the subagents whose own log ends at a request the person denied (`withoutDenied`) |
| `usage.go` | `Usage` (cumulative totals, plus `Last`: the newest main-conversation call as a `LastCall`), `UsageReader`, `ExitUsageReader` (a source whose agent writes closing totals on exit) |
| `testdata/` | Captured logs for parser tests |

### `internal/prompt`

`prompt.go` + testdata: parse the agent TUI's dialog (numbered options, cursor
lists, button rows, multi-select, typed answers), strip ANSI (`Plain`), and
fingerprint the screen. `passing.go` (`InPassing`) tells a question Codex
works on beside from one it waits on. `request.go` reads a command, edit, web fetch or MCP
tool approval drawn in exactly the shape each CLI uses (Claude, Codex,
OpenCode) into `Dialog.Request` for the auto-answer rules, and refuses
anything ambiguous (stray lines, a header and URL that disagree, OpenCode's
MCP tools). Claude's MCP approval yields its server and `Title`, in either
layout (the narrow one adds a `│ This tool:` row above the question that must
name the same tool). A command drawn on several lines yields its `Lines` only;
`ShowsCommand` tells whether a logged command draws as them, and `FetchHost`
reads a fetch URL's host. `Asking` is the stricter variant for a screen herdr
reports idle: it also needs an Enter/Esc key hint under the options.
`question.go` tells an ordinary question from everything else an agent waits on;
`codex_question.go` places Codex's by the whole panel, because Codex draws some
approvals under the same heading, and reads its notes field apart from the
question, so open notes do not change the question's id.
`opencode.go`: `OpenCodeStartupScreen` classifies an OpenCode TUI opening a
session (loading, composer ready, location unavailable, worktree picker with
or without the session's own directory). Antigravity CLI has a recorded
welcome screen (`agy_welcome`) and uses the generic dialog parser, except for a
subagent's request (`agy_subagent.go`: the card and the subagent's view as one
dialog, `SubagentView`, `SubagentWaiting`, `SameSubagentRequest`); its
approvals are not parsed into `Dialog.Request` yet. Parser changes need a captured
screen in `testdata`, listed in `testdata/fixtures.json` (agent, version,
what it shows; the `formats` list names the files and endpoints other
packages read). `compat_test.go` (`TestCompatibilityMatrix`) checks
that manifest against the screens, their banners, the tests that name them
and `agentcheck.Ranges`, and renders `docs/compatibility.md` and the table of
agent platforms in `README.md` (`make compat` writes both, the test fails on a
stale copy). The README's latest releases come from `testdata/latest.json`,
which `scripts/agent-latest.sh` writes (`make compat-latest`).

### `internal/api`

| File | Contents |
| --- | --- |
| `server.go` | `Options`, `New`, `NewWithOptions`, `Handler` (logging → guard → mux), the complete route table, JSON/error writers, health (its `pid` only for a `sameHostPeer`), SPA fallback |
| `openapi.go`, `openapi.json`, `openapi_docs.html` | The checked-in OpenAPI 3.1 contract embedded with the self-contained browsable reference; public `GET /api/openapi.json` and `GET /api/docs`; `apiMajorVersion` (also sent as `X-API-Version`); `openapi_test.go` keeps the spec in step with `server.go`, `roles.go`, `caller.go` and auth's public/trigger/runner helpers |
| `auth.go` | The operator token's hash (swapped live), its sessions' cookie, `POST /api/admin/operator-token`; path canonicalisation, host guard, origin guard, `signInRequired` (a token or accounts), the guard (identify, unlock secrets with the operator token, agent limits, `roleAllows`, `withCaller` and `model.WithActor` on the context), `POST /api/auth/session` |
| `token_guesses.go` | `tokenGuessLimiter`: distinct wrong operator tokens per client address (ten) and peer (a hundred) in 15 min |
| `roles.go` | The role table: `adminRoutes`, `operatorReads`, `selfRoutes`, `requiredRole` (reads viewer, other writes operator), `roleAllows`, 403 `role_forbidden`; `TestRoleTablesNameRealRoutes` keeps it in step with `server.go` |
| `work_features.go` | Every route in `server.go` classified for Agent mode into `groupAgentTool`, `groupAlwaysCard` or `groupNoTool` (with built `tools`, a `planned` backlog issue or a `reason`); `TestWorkFeaturesCoverEveryRoute` keeps it in step with `server.go` and `orchestrator.AgentActionNames()` |
| `thread.go` | Human-only `/api/threads` routes for the caller’s private conversations, and filing proposals into a project |
| `thread_files.go` | `/api/threads/{id}/files`: multipart upload read in memory (no temp file, `MaxBytesReader`; `file` and `sheet` fields), list, inspect, remove; refusals as 413/409/415 `file_*`, 422 `file_sheet_required` with the sheets in `error.details` |
| `thread_proposal_status.go` | `GET /api/threads/{id}/proposals`: following filed proposals back (`reaches` decides what is readable) |
| `thread_notes.go` | `/api/thread-agents/{agent}/notes`: the caller's notes with one agent and their switch |
| `thread_plans.go` | `/api/threads/{id}/plans/{plan}`: edit, discard, approve and the switch for its starts, for the thread's owner |
| `thread_agents.go` | `/api/thread-agents`: the caller's own agents, their linked projects and the upgrade notice, the General agent's level and a person's level for a shared one, and what their threads can run on (`/choices`) |
| `thread_agent_groups.go` | `/api/thread-agent-groups`: the caller's own groups of those agents |
| `thread_agent_setups.go` | `/api/thread-agent-setups/{project}`: the caller's own answers, proposal, job and approval for a project |
| `turn_tools.go` | `/api/agent-turn/mcp`: MCP over HTTP for the tools of a running Agent turn, opened by the turn's credential alone; `POST /api/threads/{id}/actions/{action}` |
| `thread_sources.go` | `PUT /api/threads/{id}/sources` and the caller's per-project read check the orchestrator re-runs each turn |
| `thread_reports.go` | `/api/threads/{id}/reports`: list, create (replay by `client_id`), read a revision, delete, start or stop a job, save an edit or restore; `ReportError` maps to 409 |
| `thread_schedules.go` | `/api/threads/schedules` and `/api/threads/{id}/schedules`: list, create, change, delete, run now |
| `timezone.go` | `personZone`: the caller's timezone for Work sources and Insights, the account's choice, else a known zone in `X-Platform-Timezone` |
| `voice.go` | Human-only `GET /api/voice` and `POST /api/voice/transcriptions` (`audio/wav` only, `MaxBytesReader` at `MaxVoiceBytes`) |
| `users.go` | `GET /api/auth/status` (`authStatusView`), `POST /api/auth/login` (`signInLimiter`: five failures per username in 15 min, four checks at once) and `/logout`, `/api/users` (admin) and `/api/users/directory`, `/api/me` and its password, sessions and tokens; `platform_session` cookie; the status's `require` and `methods`, the login's `second_factor` |
| `sign_in.go` | `requestOrigin`/`passkeySite` (the RP ID from the page's origin), `/api/auth/passkey*`, `/api/auth/oidc/{start,callback}` (the `platform_oidc` binding cookie, a 303 to `next` with `sign_in_error`), `/api/me/{passkeys,identities}`, `/api/admin/sign-in*`; `signInError` maps the refusals. `signInStartLimiter` (`allowSignInStart`: ten starts a minute per client and ceremony kind, 429 `too_many_attempts` with `Retry-After`); `clientAddress` is the peer or a local proxy's rightmost `X-Forwarded-For` (else `X-Real-IP`) |
| `container_gateway.go` | `ContainerHandler(taskID)`: the API a run's gateway serves, `/api/` only, operator token and cookie dropped, a live run token of that task required (`/api/health` exempt), then the normal chain |
| `caller.go` | `caller` (agent with its task and project, user, session, accounts; `role()`, `actor()`), `identify` (run token, then session cookie, personal token, operator session or token), `humanGateRoutes`/`humanGate` (403 `human_gate`), own-task secret scope (403 `task_scope`), `requestCaller` (the `orchestrator.Caller` handlers pass on) |
| `support.go` | Report a problem: `GET /api/support/report` (`[support] issue_url` or the release's tracker, whether it is the public one, the environment summary, version) and `GET /api/support/bundle` (the zip from `bugreport.Write`; the checks rerun unless a full run is under 5 min old; `task`, `messages`, `lines`); `supportRedactor` (project folders, home, the server's account name) |
| `health_checks.go` | Settings › Health: `healthChecks` (the last report, one run in flight shared by callers, detached with a timeout), `StartHealthChecks` (a run 15 s after start, then every 30 min, and once another terminal host answers than the last report saw, `runtimeHost` polled every 15 s; `health.updated`), `GET /api/health/checks` (`fresh`, `deep` for the human only), `POST /api/health/fix` (`state.secure`, `container.home.secure`; human gate), `GET /api/health/diagnostics`, the dashboard's `health` summary, `errorHint` (the error envelope's `hint`) |
| `stream.go` | SSE stream, `ready`/`resync`, 15 s keepalive |
| `metrics.go` | Prometheus text and HTTP counters |
| `admin.go` | Backup/export endpoints: `POST /api/admin/backup`, `GET /api/admin/backups`, `GET`/`DELETE /api/admin/backups/{name}` (download as `application/zstd`, `application/gzip` or `application/vnd.sqlite3`; delete), `GET /api/admin/export` |
| `projects.go` | Project endpoints, `/api/fs` browser, import |
| `files.go` | `GET /api/projects/{id}/tree`, `/file`, `/git-status` and `GET`/`POST /checkout` for the file pane; below operator in the project, secret-looking files are left out (`hidden_secrets`) and refused (403 `secret_file`, `hidesSecretFiles`) |
| `membership.go` | Project membership in the guard, for a limited person and every agent (its task's project; `limited()`): `projectScopes` (every route they reach, by how its project is found: `scopeNone`, `scopeEvery`, `scopeRequest`, `scopePath`, `scopeRow`, `scopeIssue`, `scopeFiltered`, `scopeBody`; first match wins, unlisted is refused), `limitProjects` (404 `not_found` for another project's row, 403 `project_forbidden`, 403 `role_forbidden` "in this project"), `projectAllowed` for a create body's project, `reachableProjects`/`reachablePauses`/`reachableRepos` for the filtered lists; `TestProjectScopesCoverEveryRoute` keeps the table in step with `server.go` |
| `filters.go` | Query → store filters |
| `phase3.go` | Diff/merge/cleanup/pull request/follow-up, templates, search and queue endpoints |
| `knowledge.go` | Archived named agents (reads; writes refused) and `GET /api/archived-agents`, skills (and a skill's supporting files) and memories endpoints |
| `review.go` | Rubrics, checklist checks, learning accept/dismiss |
| `checks.go` | `/api/checks` CRUD and `POST /api/tasks/{id}/checks/run` |
| `dialog_rules.go` | `/api/dialog-rules` CRUD (writes are human gates) |
| `connection_tools.go` | A project's tool settings, `/api/tasks/{id}/mcp/{connection}` (`mcp.Serve`), and an API connection's request and value for a sandboxed run |
| `connections.go` | `/api/connections` CRUD, the catalogue (`GET /api/connections/catalog`, `POST /api/connections/catalog/{template}`), project opt-out, `/api/secrets` CRUD (project and shared, `?shared=true`), the task's secret list, `text/plain` read and request, `/api/secret-requests/{id}/approve|deny|revoke` |
| `personal_secrets.go` | `/api/me/secrets` (the caller's personal secrets; a viewer may list and delete, not write) and `POST /api/me/secrets-key/unlock` (an admin's password opens a locked key; counted by the sign-in limiter), `POST /api/me/secrets-key/passkey/options` and `/passkey` (a passkey does) |
| `registry_logins.go` | `/api/registry-logins` CRUD (writes are human gates) |
| `agent_logins.go` | `GET`/`PUT`/`DELETE /api/agent-logins` (writes are human gates) |
| `agent_accounts.go` | `GET /api/agent-accounts` and `PUT /api/agent-accounts` (the write is admin and a human gate) |
| `schedules.go` | Schedule endpoints |
| `webhooks.go` | `/api/webhooks/test`, `/destinations`, `/deliveries`, `/deliveries/{id}/redeliver` |
| `push.go` | `/api/push`, `/api/push/devices[/{id}[/test]]` (origin from the `Origin` header), `/api/notifications/held[/release]`, `/api/notifications/desktop` (per person with `task_id` and `event`); registers the `.webmanifest` MIME type |
| `notify_people.go` | `personOf` (the caller as an `orchestrator.Person`), `/api/me/notifications`, `GET /api/waiting`, `GET /api/notifications`, `POST /api/notifications/read`, `GET /api/tasks/{id}/watchers`, `PUT/DELETE /api/tasks/{id}/watch` |
| `model_preferences.go` | `/api/me/model-preferences` and `/effective`: the caller's own, never a run token's |
| `spend.go` | `GET`/`PUT /api/spend-policy` |
| `settings.go` | `PATCH /api/settings`, `POST /api/settings/reset` (`GET /api/settings` is in `server.go`) |
| `updates.go` | `GET /api/updates`, `POST /api/updates/check`, `GET /api/updates/whats-new`, `POST /api/updates/whats-new/seen` |
| `pause.go` | `GET/POST /api/pause`, `POST /api/resume`, `GET/POST /api/stop-all` (scope from the body or `?project_id=`, never the project header) |
| `triggers.go` | Trigger CRUD, run-now, unauthenticated `/fire` |
| `issues.go` | `/api/issues` and `/api/issue-views` endpoints |
| `pullrequests.go` | `GET /api/pull-requests`, `GET /api/pull-requests/status` and `/statuses` |
| `bake_offs.go` | `/api/bake-offs` list/create/get and `/keep` (keep one or explicitly close without a winner) |
| `artifacts.go` | Artifact endpoints, raw sandbox (`serveArtifactHTML`), image bytes (`serveArtifactImage`), revisions, diff and restore |
| `images.go` | Multipart image upload, image serving (nosniff, sandbox CSP) |
| `agent_setup.go` | Old project setups: read and discard; starting and applying one is refused |
| `claude_accounts.go` | Claude account endpoints; `GET`/`PUT /api/agent-billing` |
| `fake_herdr_test.go` | Reusable fake herdr server and HTTP test harness |
| `*_test.go` | Route, auth, lifecycle, SSE and integration tests |

`internal/api/dist` is the Vite build embedded with `//go:embed all:dist`.
Only `.gitkeep` is tracked; everything else is generated by `make web`,
including the `.br` and `.gz` siblings `web/scripts/compress.mjs` writes for
text files. `spa` in `server.go` picks one by `Accept-Encoding`, serves
hashed `/assets/*` as immutable, and revalidates `index.html`, `sw.js` and
the manifest.
`Options.UI` overrides that filesystem; the shared test servers pass the
`testUI` fixture (`server_test.go`), so `go test ./...` passes without a UI
build.
`handleHealth`, `handleAgents` and `handleLimits` live directly in
`server.go`.

### Other backend packages

| Package | Files and role |
| --- | --- |
| `internal/container` | `container.go`: `Runtime`, `Find` (podman, else docker; Podman's docker shim taken as podman; rootless and kernel through `info`, `Runtime.VM` when the kernel is not this machine's), `InVM`, `BuiltinImage`/`BuiltinDockerfile` (embedded `agent.Dockerfile`, tag from its hash), `ImageExists`, `BuildBuiltin`, `Spec`/`Mount`/`RunOptions` (the `run` options up to the image: `--rm --init`, `-d` with `Detach`, labels, `--cap-drop ALL`, `no-new-privileges`, user mapping per engine (`uid:gid`, or the bare uid with `AgentGroups`, which on a rootful Docker mounts no generated `passwd`/`group`) or `0:0` with `Root`, limits, `--mount` with comma-free absolute paths or a named volume), `VolumeNameOK`, `Names`/`Remove` (the sweep and a stopped run; Podman with `--time 0`), `SignedIn` (Antigravity CLI's credential store is unread, so `ok` is false), `LoginCommand` (Codex by device code and Antigravity CLI `--no-browser` without host network), `EngineEnv` (the server's `DOCKER_HOST`/`CONTAINER_HOST`/… that the wrapper pins); `home.go`: `Instance` (data-dir hash label), `NeedsPasswd`, `AgentIsRoot` (rootless Docker), `EnsureHome` (0700, git identity copied once), `WriteUserFiles`; `sandbox.go`: the embedded `sandbox-seccomp.json`, `WriteSandboxProfile`, `NestedSandboxOptions` (seccomp profile + unmasked `/proc` per engine, `CAP_SETFCAP` on a rootless Docker), `SandboxProbe` (bwrap and socat present, bwrap sets up Claude's namespaces); `devcontainer.go`: `FindDevcontainer` (`.devcontainer/devcontainer.json`, `.devcontainer.json`, one subfolder definition, through an `os.Root`), `ParseDevcontainer` (image, Dockerfile/context/args/target inside the project, or a compose service; features; `containerEnv`/`remoteEnv` as ENV with `${containerEnv:NAME}`; notes on lifecycle commands and run options, each with its panel message in `NotesMsg`), `StripJSONC`; `compose.go`: `readCompose` (dockerComposeFile + service: the service's image or build merged across files, paths from the first file's folder, `environment` into the image, notes on run options and other services; `extends`, `dockerfile_inline` and remote contexts `Unsupported`), `composeServices`/`yamlMapping` (YAML nodes, aliases and `<<` merge keys), `interpolate` (Compose variables as if unset: defaults taken, the rest refused); `features.go`: `Feature`, `parseFeatureRef` (OCI, https tarball, `./` folder), `featureOptions`, `readFeatures` (options, `overrideFeatureInstallOrder`, `devcontainer-lock.json` pins checked by `checkPin`, local features hashed), `featureSetHash`; `feature_fetch.go`: `featureClient` (https only, local addresses refused at dial time, proxy excepted), `RegistryLogin` (never prints its password), `RegistryLogins`, `RegistryHost`, `registry` (anonymous Bearer token, or the registry's login as Basic credentials to its own token service or to itself; a failed lookup falls back to anonymous; manifest and layer digests checked), `fetchTarball`, `unpackFeature` (through an `os.Root`, files and folders only), `copyLocalFeature`; `feature_stage.go`: `featureBuild`/`featuresTag`, `readFeatureMeta`, `fetchFeatures` (with `dependsOn`), `orderFeatures` (rounds by `dependsOn`/`installsAfter`, override first), `imageUsers` (`_REMOTE_USER`/`_CONTAINER_USER`, and the agent layer's `DELTA_AGENT_REMOTE_USER`), `featureDockerfile`/`featureEnvFile`/`featureInstallScript` (the Dev Containers CLI's layout), `buildFeatures` (the stage, labelled `dev.platform.features`), `ImageFeatures`/`FeatureRecord` (its notes and `notes_msg`); `contexthash.go`: `contextFingerprint` (`git ls-files -s` plus changed files as git blob ids; path/size/mtime outside git), `runGit`; `project_image.go`: `ImageRequest`/`ImagePlan`/`ResolveImage` (source auto/default/image → builtin, configured, image or devcontainer plan; base tag with the context fingerprint, features stage tag; `AgentRoot` for a rootless Docker; the operator's ids and container home for the agent's user), `agentLayer` (the generated layer Dockerfile: the built-in Node's `agentChownJS` chown of the image user's old uid to the agent's uid before the rewritten users are copied in last; tag `delta-agent-project:<hash>`), `ImagePlan.AgentGroups`; `agent_users.go`: `agentUsers`/`newAgentUsers` (the operator's uid, gid and names, the container home, and the agent's container owner uid: 0 with `AgentRoot`; nil for root), `usersStage` (the `platform-users` stage of the built-in image that rewrites the project image's `/etc/passwd` and `/etc/group` and writes `renumber`), `usersProgramLines` (the awk program: the uid's entry first with the operator's gid and the container home as its home, the image user's entry renumbered to it and its old uid reported to chown, the image user's groups joined, never a gid an engine reads as 0), `ImageStatus` (ready, missing, outdated by the `dev.platform.agents` label), `EnsureImage` (built-in first, base pulled or built, features stage, layer labelled; `Pull`, `Force`); `image_pull.go`: `Pull` (with the stored login for the image's registry, else the engine's own), `imageRegistry`/`loginHosts` (Docker Hub by three names), `pullAs` (Docker: `dockerAPIPull`, `POST /images/create` with `X-Registry-Auth` on the socket `dockerSocket` reads from `docker context inspect`; Podman: `podmanPull`, a one-pull owner-only `--authfile`; a refusal explained by `refusalHint`), `pullBuildBases` (a Dockerfile's bases with a stored login pulled before its build; with `--pull` the others too and the build without `--pull`), `registryRefused` (the engines' refusal messages), `tailBuffer`; `dockerfile_images.go`: `dockerfileImages` (FROM and `COPY --from` images with global ARGs and build arguments put in; stages, heredocs, continuations and the escape directive read); `buildcontext.go`: `snapshotContext` (git-listed or walked context copied root-to-root, symlinks kept, caps, state refused); `gateway.go`: `GatewayMount`/`GatewaySocket`/`GatewayPort`/`GatewayURL`, `RelayArgv` (socat relay on the container's loopback before the command), `ProxyEnv` (allowlist proxy variables), `GatewayProbe` (an HTTP request on the socket, retried for five seconds), `Transport` (`socket`, or `relay` for an engine in a VM; `DELTA_AGENT_CONTAINER_GATEWAY` forces either), `RelayHost`, `RelayArgs` (the relay container), `RelayPort`, `EnsureVolume`/`Volumes`/`RemoveVolume`, `ListenerReach` (whether a container reaches a listener on this machine); `containertest`: a real container that stays up in a test (`CONTAINER_LIVE`, `CONTAINER_LIVE_IMAGE`) |
| `internal/egress` | stdlib only. `ask.go`: `Asks` (holds a connection while a person is asked; one question per host and port, its bounds), `Gateway.Answer`, `Policy.Open`; `policy.go`: `Rule`/`ParseRule`/`ParseRules` (host, `*.domain`, IP, optional port; config validates `allow` with it), `Policy.Allows`, `AgentHosts`/`AgentRules` (each built-in agent's model API and sign-in hosts); `address.go`: what an address is (`classify`: public, private, this machine, never) and `NewSandboxPolicy` (a run in the sandbox: what a listed host opens, `Gateway.Reserved`); `gateway.go`: `Gateway` (origin-form → API handler; CONNECT and absolute `http://` → proxy when a `Policy` is set, own resolution, loopback/link-local/multicast/own-interface addresses refused, 403 + `X-Platform-Egress: blocked`, `OnBlock`), `Listen`/`Server` (Unix socket 0600, kept on close, tunnels closed with it), `ListenTCP` (loopback only, for the relay transport; `Addr`/`Port`), `SocketPathOK` |
| `internal/mcp` | stdlib only. `client.go`: `Client` (`Tools`, `Call`, `Changed`) over `http.go` (`Connect`, `ConnectSSE`; no redirects, same origin) or `stdio.go` (`Program`); `mcp.go`: `Tool.Fingerprint`, bounds, `ErrorResult`; `serve.go`: `Serve` with a `Backend`, one message per POST, no batch. `mcptest`: a server for tests whose tools can change |
| `internal/homefs` | Package `os` for paths that an agent can write: below a folder given to `Confine` every path is opened through `os.Root`, so no link leads out; any other path goes to `os` unchanged. `ReadFile` stops at 16 MiB there, and `RemoveAll` takes one step per folder, however deep the agent made them. `CheckDB`/`SameDB` guard an SQLite file, which opens by name |
| `internal/taskhome` | `Prepare` (the home, its links into the sign-in folder, its mounts), `Dir`, `SignInDir`, `SignInAccess`, `NewLogin` (signing in for the sandbox); `agenthome.go`: the home one agent's tasks share (`AgentDir`, `AgentSignedIn`) and an added Claude account's folder in it (`MakeClaudeAccount`); `checkhome.go`: the home of a task's checks; `personal.go`: the read-only copy of the person's instructions and skills; `firstrun.go`: Antigravity CLI's first screens marked as seen; `search.go`: its web search switched off by a hook. Used by `orchestrator`, `runner` and `cmd` |
| `internal/modelstub` | A server that answers as the Anthropic, OpenAI Responses and Gemini APIs from a list of steps (`Step`: a tool to call with its input, or text), per task, and keeps what was asked (`Requests`, `Results`). Only for tests: `TestLiveSandboxEscapes` in `cmd/delta-agent` |
| `internal/sandbox` | `Check` (fails closed on a version, part or rule this build does not carry out; `carriedOut` lists the words it does), `Policy` (the gateway's hosts), `CheckPolicy` (those of a check), `Mounts` (read-only tree with a writable artifact folder), `ReadOnlyGit` (the mounts of what runs beside a task with a Git folder of its own). For bubblewrap: `tools.go` (`FindProgram`, `ToolFolders`, system folders), `box.go` (`Box`: the `bwrap` arguments and `Spec`), `bwrap.go` (`Bubblewrap`: present, new enough, allowed; `Unusable` with its remedy), `commands.go` and `launch_linux.go` (`RunCommand`: `sandbox-exec` outside, `sandbox-enter` and `sandbox-relay` inside), `limit_linux.go` (`holdTo`: no box outside its memory scope), `seccomp_linux.go` (the calls refused). Used by `orchestrator` and `runner`; the recipe itself is `model.SandboxRecipe` |
| `internal/events` | `bus.go`: `Type` constants, `Event`, `Bus`, `Publish`, `Subscribe` |
| `internal/tunnel` | `tunnel.go`: the runner connection: `Dial` (HTTP/1.1 upgrade to `platform-runner/1` with the token and a `Hello`), `Accept`, then HTTP/2 with prior knowledge over it (`Serve` on the runner, `Peer` on the server, pings), `Stream`/`ServeStream` for full-duplex herdr connections |
| `internal/runnerapi` | The runner's JSON operations (paths, request/response types, error codes) and `Client.Call`; `review.go`: the review operations (git, requests, files pane, checks) and the refusal codes that stand for worktree and projectfs errors (`CodeFor`; `Error.Unwrap` gives the error back); `branches.go`: the branch operations of the Branches page and the project checkout (`git/branches`, `unmerged`, `delete-branch`, `remove-checkout`, `checkout-state`, `toplevel`, `switch`, `upstream`, `fetch`, `fast-forward`) and `request/status`, feature `branches-1`; `push.go`: what the Git host has of a branch, feature `branch-push-1`; `PathLimits` (its plan usage, a `limits.Snapshot`) and `PathFolders` (the folder picker); `sys.go` the machine operations and `container.go` the container operations (the prepare answer's `Transport` and `Relay`), with the features that announce them (`machine-1`, `container-1`, and `sandbox-1` for a run's sandbox recipe); `events.go` the event stream (`PathEvents`, `Event`, `events-1`) and `Client.Stream`; `upkeep.go`: the background jobs' operations (`agent/server`, `scratchpad/clean`, `transcript/claude-recount`, feature `upkeep-1`; `TranscriptOpenRequest.Until`, `Facts.Executable`); `scopememory.go`: `scope/memory` and `scope/memory-lift`, feature `scope-memory-1`; `pressure.go`: `PathPressure` and `PressureResponse`, the runner's own memory pressure (`some avg10`), feature `pressure-1`; `move.go`: the move operations (`move/check`, `move/bundle`, `move/import`, `move/remove`, feature `move`) and `Client.Download`/`Upload`, which stream a bundle as the body with its JSON in the `Platform-Move` header; `start_target.go`: `worktree/on-branch` and `git/merge-base`, feature `start-target-1`, a task's start from one of the runner's branches or worktrees; `exact.go`: `git/exact-state` and `git/exact-merge`, feature `exact-merge-1`; `gitguard.go`: `git/guard`, feature `git-guard-1`, records a folder's repository before the agent user gets it, and `git/look`, feature `git-look-1`, what a person's own Git would meet in a run's repository; `container/answer`, `git/push-exact` and the event `sandbox.ask`, feature `sandbox-ask-1`; `gittask.go`: `git/task`, feature `git-task-1`, takes, offers, releases and lists the tasks' own Git folders, and shows them their subtasks' branches (feature `git-task-subtasks-1`); `gitkept.go`: `git/kept`, feature `git-kept-1`, lists, compares and settles the commits that were kept apart; `agentbridge.go`: `codex/bridge`, feature `codex-bridge-1`, a stream to the socket of a run's Codex bridge |
| `internal/runnersys` | The machine operations' handlers (`Machine{DataDir, Home, Executable}.Routes`): `sys/exec` (argv, no shell, bounded time and output), `stat`, `read`, `write` (atomic), `mkdir`, `list`, `remove` (never `/`, the home or the data directory), `symlink`, `user`, `lookpath`, `facts`. The runner mounts them; orchestrator tests mount them on temporary folders as a fake runner |
| `internal/agentproc` | An agent's processes from /proc, taking the /proc root: `FindAgent` in a pane's foreground processes, `RunServer` (the OpenCode TUI's private server), `ServerEndpoint` (its loopback port and password, same network namespace only), `ListOpenCodeMCP`, `MCPServers`; `LookServer` (one look of the server-lost watch: the TUI kept by pid and start or found in the pane, its server, `NeedPane`) and `OOMKills` (the cgroup's `memory.events`); `scopememory.go`, `LookScope` (a run's memory cgroup: usage, limits, throttle and OOM counts, pressure) and `LiftMemoryHigh` (refused for any cgroup that is not a run's scope); `scopeend.go`, `WatchOOM` (a scope's OOM counts while it lives), `EndScope` (SIGTERM, then `cgroup.kill`, for what an ended run left in its scope; refused likewise, and nothing while a protected process is in it) and `InScope`. These two are all the package changes; the rest reads. Used by the orchestrator (this machine) and the runner (its own) |
| `internal/runner` | `delta-agent runner`: `runner.go` (`New`: its own data dir, terminal host, runtime lock, worktree manager, transcript registry; `Run`: dial with backoff, serve the tunnel; hello `AgentVersions` (each installed CLI's `--version`) and features `agent-versions-1` and `agent-container-version-1` (live host and image reads via `agent/versions`), `review`, `machine-1`, `container-1`, `sandbox-1`, `sandbox-hosts-1`, `sandbox-ask-1` (`sandbox_ask.go`: a gateway's questions over the event stream, and their answers), `git-task-1`, `events-1`, `move`, `checks-isolated-1`, `branches-1`, `branch-push-1`, `upkeep-1`, `start-target-1`, `scope-memory-1`, `scope-end-1`, `pressure-1`, `git-look-1`; `scrubTaskScopePath`); `handlers.go` (herdr streams to its host, transcript handles read under the home and Claude account folder the server names, worktrees, diffs, `files/write` confined by `os.Root`, `files/read`, `writeGitError`, the machine operations); `pressure.go` (`GET /v1/pressure`: this machine's `/proc/pressure/memory`); `review.go` (branch status, merge with `busyGuard`, git status, request target/open/find with this machine's CLIs, `fs/list`/`fs/read` through projectfs, `checks/run` through `checkrun.RunProcess`: `sh -c`, or the server's prepared `Argv` with `EnvKeep`, a session, a scope's `cgroup.kill` and `AgentStop`, or a check's container from `checkContainer`); `pool.go` (its own `limits.Collector` over its home for the kinds the server asks and it has, plus the held Claude credentials the server sends in `LimitsRequest`, `folders` for the picker; `path/exists` also says whether it is a git checkout); `pending.go` (`transcript/pending`: open calls and Claude's tool-hook records for a log-confirmed auto-answer; `opencode/mcp`); `container.go` (engine (`findEngine`), image plan and build, home/passwd/seccomp files, the run's gateway forwarding `/api/` to the server with the run's token only and proxying the allowlist, one-shot containers (`oneShotSpec`, shared by `container/run` and a check's `checkContainer`, which `removeCheckContainer` removes once its client ends), list and remove; the relay transport on a VM engine, `listenGatewayTCP` with the `port` file, `relayName`, `ensureRelay` (from the gateway probe and the gateway call), `gatewayMount`, `removeGateway` (relay and volume after the run's container, the folder last), `refuseOpenListener`); `events.go` (`GET /v1/events`, the gateways' queued refusals pushed as they happen, `eventSignal`, requeued when unwritten); `move.go` (bundle a task's branch and uncommitted changes, check one out from a received bundle, remove the checkout a move left); `upkeep.go` (`agent/server` through `agentproc.LookServer` on its own /proc, `scratchpad/clean` with this machine's cleaner or as the agent user through its own binary, `transcript/claude-recount`); `branches.go` (the branch operations through `internal/worktree`, `remove-checkout` only of a worktree the repository lists and never its main checkout (`ownCheckout`), a request's status with this machine's CLIs); `start_target.go` (`worktree/on-branch` through `Manager.CreateOnBranch` under its own worktree folder, `git/merge-base`); `exact.go` (those two, through `internal/worktree`); `gitguard.go` (its own records of repositories, `git/guard`); `gitkept.go` (`git/kept`); `agentbridge.go` (`codex/bridge`: relays a run's bridge socket, 410 when there is none) |
| `internal/childproc` | `Bound`, `Run`, `Settle`: a command in a session of its own whose whole process group gets SIGKILL when its context ends, with a finite wait for output a stray child holds open. Every git call that can reach a host and every gh/glab/az call goes through it (`detach_unix.go`/`detach_other.go`) |
| `internal/checkrun` | A check's command on any machine: `TailBuffer`, `SetProcessGroup`/`SetSession`/`SignalGroup` (unix and not), `Environ` (without named variables), `EnvironOnly` (only named ones), `DirResult`, `RunProcess` (a prepared `Process`, the server's and the runner's: own group or session, timeout/cancel TERM then KILL through `Signal` when set, the scope's `cgroup.kill` first (`scope.go`), a bounded wait, kill after exit, `Cleanup`), `AgentStop` (kill as the agent user through sudo on sudo's group, the processes below it and their groups, earlier finds by start time, read from `/proc`), and `Run` (the plain `sh -c` check) |
| `internal/userauth` | stdlib only. `userauth.go`: roles (`RoleAdmin`/`RoleOperator`/`RoleViewer`, `ValidRole`, `RoleRank`), `CheckPassword` (10 characters to 1024 bytes), `HashPassword`/`VerifyPassword` (PBKDF2-HMAC-SHA512, 210,000 iterations, `pbkdf2-sha512$iter$salt$key`), `DummyVerify`, session (`pls_`) and personal API (`plu_`) tokens with `HashToken` (SHA-256), `NormalizeUsername`, `NormalizeDisplayName`; `SetTestIterations` for tests |
| `internal/webauthn` | stdlib only. `webauthn.go`: the relying party (`RelyingParty`: a host name over https, or localhost; never an IP), L3 JSON options (`NewCreationOptions`, `NewRequestOptions`), `VerifyRegistration` (attestation `none`, flags, COSE key) and `VerifyAssertion` (challenge, origin, RP ID hash, UP/UV, signature, counter), `ParsePublicKey` (ES256, EdDSA, RS256); the PRF extension (`AskPRF`/`AskPRFOf` on the options, `PRF()` on both responses, read forgivingly); `cbor.go`: a bounded CBOR decoder. `webauthntest`: a software authenticator for tests |
| `internal/oidc` | stdlib only. `oidc.go`: `Client` (discovery cached 1 h, JWKS with a throttled refetch on an unknown `kid`, bodies capped at 1 MiB), `AuthCodeURL` (PKCE S256), `ExchangeCode` (client_secret_basic, or none for a public client), `VerifyIDToken` (RS/PS/ES/EdDSA, issuer, audience, `azp`, expiry, nonce) → `Claims` (email lowercased, `email_verified`, `hd`, groups); `CheckIssuer`. `oidctest`: a fake provider |
| `internal/bugreport` | The bug report bundle, `delta-agent bug-report`'s and Report a problem's. `bugreport.go`: `Environment`/`Agent`, `Bundle`, `Write` (one zip folder: README.txt, report.md, environment.json, doctor.txt/json, config.toml, settings.txt, logs/, task/), `Summary` (an issue's Markdown), `IssueFormURL` (GitHub/Gitea/Forgejo `title`/`body`, GitLab `issue[title]`/`issue[description]`; `web/src/lib/issueForm.ts` ports it), `IssueFormFits` (whether a link is short enough to open), `LogsFrom`; `redact.go`: `Redactor` (`Text`: the given masker, then URLs, email addresses, project folders as `[project N]`, the home as `~`, the account name as `[user]`; `Log` also withholds `agent`/`branch`/`title`/`name`/`prompt`/`text`/`query` values); `config.go`: `Config`/`ConfigTOML` (secret keys, addresses and identities `[redacted]`); `logs.go`: `logTail` (the last N lines of a 4 MiB tail, and the task's lines of 32 MiB); `task.go`: `ReadTask` (an allowlist of the task's and runs' fields, events with free text replaced by its length, messages only when asked); `host.go`: `HostDetails` (distribution, kernel, WSL, container) |
| `internal/health` | stdlib only. `health.go`: `Check` (id, group, status, title, summary, explain, detail, `Fix`: text, command, server action, UI link), `Fact`, `LogFile`, `Report`/`Summarize` (`Summary.Ready`: checks ran and none failed), `Verdict` (doctor's last lines), `Reporter`, `Collector` (the API's), `Printer` (doctor's `OK`/`INFO`/`WARN`/`FAIL` lines with the explanation and fix indented below), `Tee`, `Run`; `lines.go`: `Line` (a probe's status and message, as doctor prints it), `RunCommand` (the "Run this command" fix of a finding that quotes its command), `QuotedCommand`; `explain.go`: `Explain` (a raw Go error in plain words: herdr missing, protocol, not found, disk full, database busy, permission, runtime unreachable, timeout), used for the API error `hint` and the runtime's `hint`; `disk_unix.go`/`disk_other.go`: `DiskSpace` |
| `internal/gitguard` | The host's git in folders a task's agent writes in. `gitguard.go`: `Command` (git in a folder, on its recorded repository; every git call on a checkout is made with it), `PrepareCLI` (the same for gh, glab and az), `Belongs`, `AgentWrites`; `store.go`: `Store`, the records in `<data dir>/git-guard` (`Created`, `Adopt`, `Forget`, `Isolate` with a container's `Mounts`), `ErrChanged`; `repository.go`: finds a repository without running git; `audit.go`: which configuration and hooks count in an isolated agent's folder; `common.go`: the folder in the store that git reads the checked configuration from, `DropBranchConfig`, `InheritConfig`; `watch.go`: what a person's own Git would meet there (`Started`, `Look`, `Ended`), with `birth_*.go` for a file's time of birth; `rewrite.go`: the options that keep git out of nested repositories; `limits.go`: which folders a command may write in and which programs run outside that limit, `searchLinks` where there is no Landlock; `taskrepo.go`: a task's own Git folder in `<data dir>/git-tasks` (`TaskRepo`, `Mounts`, `Offer`); `taketask.go`: its commits into the repository (`Take`, `Release`, `Taken`, `Aside`); `kept.go`: the commits kept apart, listed and settled (`KeptCommits`, `SettleKept`); `taskconfig.go`: its config; `submodules.go`: why it makes none, and the mounts that see to it; `partial.go`: refuses a partial clone; `subtaskrefs.go`: its subtasks' branches (`OfferSubtasks`) |
| `internal/confine` | `Git` limits a command that was not started to a few folders: the command becomes this binary, whose `init` applies Landlock and executes git (`confine_linux.go`). `outside_linux.go`: the parent that runs credential helpers, ssh and GnuPG without the limit. `Script`: the same as a shell script, for the git that gh, glab and az start. `Available` is false on other systems |
| `internal/worktree` | `worktree.go`: create/remove; `handover.go`: `FindHandover` (the host has a branch's commits on the base, or on another branch with an open request into it); `uninstall.go`: `PlanUninstall` (task worktrees under the configured worktree root and unclaimed local task branches, by task id or legacy prefix, per project repository), `ApplyUninstall` (real `git worktree remove`, local branch deletion; idempotent); `init.go`: `InitRepository` (a first commit on `main` as a given author, with the operator's signing, hooks and identity kept out: the sample project, and a new project's folder with an empty commit); `clone.go`: `CloneURL` (remote URLs only: no local path, `file://`, transport helper or credentials), `CloneBranch`, `HTTPSHost`, `RepoName`, `FolderName` (a folder's name from a project's), `ValidFolderName`, `PrepareClone` (makes the folder first so an existing one is refused untouched), `CloneInto` (`git clone --progress` with no prompts in a session of its own, `ParseCloneProgress` reports git's phases, a `CloneCredential` reaches git through a helper bound to one host, a cancel kills the process group, removes only what it made, `ErrClone` with a short reason, `ErrCloneCanceled`), `Clone`; `diff.go`: patch; `merge.go`: task merge entry point; `branches.go`: branch listing, `MergeInto` (in-checkout or ref-only merge), `mergeCheckout` (the checkout `MergeInto` merges in, also reported as the listing's `BaseCheckout`), `DeleteBranch`, `UnmergedCommits`, `DefaultBranch`; `applied.go`: `patchIndex`, the squash/rebase-merge test behind `merged_by: "patch"` (tree and `git patch-id` comparison, budgeted, read-only); `status.go`: project git status (and checked-out branch) for the file tree; `checkout.go`: `CheckoutState` and `SwitchBranch` for the file pane's branch switcher; `checkout_exact.go`: `ReadCheckoutPoint` (where a checkout stands, what is uncommitted, how far its upstream is) and `MoveCheckout` (fast-forward or switch from exactly one commit to exactly one other; never forced); `snapshot.go`: temp-index checkout snapshots and snapshot diffs; `move.go`: `BundleTask` (a task's branch, and its checkout's uncommitted changes as a commit beside it, as a git bundle with only what the receiver lacks), `ImportTask` (a new worktree for the task on the moved branch, the changes restored uncommitted; refuses a diverged branch or a dirty earlier checkout), `RemoveMoved` (the old checkout, only while it is exactly what was carried), `HaveCommits`; `pr.go`: provider (GitHub/GitLab/Azure DevOps) detection, remote choice, push, `gh pr create` / `glab mr create`, read-only request target; `azure.go`: Azure DevOps remote parsing (organization, project, repository), the `az` extension and access check, `az repos pr create` / `pr list`, description limit; `prfind.go`: `FindRequest` (a branch's request through `gh pr list` / `glab mr list` / `az repos pr list`, open first); `prstatus.go`: `ParseRequestURL`, `RequestStatus` (live state, reviews, comments and CI through `gh api graphql`, `glab api`, `az repos pr show` / `pr policy list` / `devops invoke`, normalised per provider), `RequestStatusCode`; `signin.go`: a sign-in to a Git host that hangs, told apart from one that is missing or refused (`ErrSignInNoAnswer`, `SignIn.Ask` through `git credential fill`, `ReadRemoteHosts`); `exact.go`: `TreeState` and `WatchTree` (the commit a check ran on, and whether anything was uncommitted before or after), `ReadExact` (a worktree against its branch and base), `MergeExact` (merges exactly one commit into a base that it contains, only when neither moved; no hooks, no push) |
| `internal/limits` | `limits.go` snapshot/cache, `claude.go` the formats in which Claude Code reports plan usage (status line input, `rate_limit_event`, `/usage`) and the rows made of them (`ClaudeRows`, `StillFull`), `codex.go`, `opencode.go`, `agy.go` readers (agy also maps models to its Gemini/3p window groups and reads its default model), `windows.go` the one rule for which windows a model draws on (`WindowsForModel`; it asks a `ModelLines`, the model catalogue, for Claude's lines), `claude_keychain.go` macOS sign-in lookup for Settings, `resets.go` Codex reset redemption |
| `internal/pricing` | `pricing.go`: `Rates`, `Tier`, `Price.Cost` (disjoint `Tokens`, tier by prompt size, absent cache rate = input, absent reasoning rate = output), `Table` (`Parse` a models.dev catalog forgivingly, `Lookup` by provider/model, `Over`, `Marshal` one model per line); `catalog.go`: embedded `models.json` snapshot (`Embedded`), `Catalog` (atomic table in use), `Fetch`, `Refresher` (`LoadCache`, `Refresh`, `Run`: daily, hourly retry after a failure); `gen.go` (`go generate`, `make pricing`) rewrites the snapshot |
| `internal/webread` | stdlib and `golang.org/x/net/html`. `webread.go`: `Reader.Read` (scheme, port and redirect rules, resolve then dial the checked address, no proxy, size and type limits, charset), `Error` with its reasons; `address.go`: `public`, the ranges refused and this machine's own networks; `html.go`: visible text from the token stream |
| `internal/datafile` | stdlib and `internal/model` only; pure and bounded. `datafile.go`: `Read` (refusals by content: `too_large`, `empty`, `binary`, `not_utf8`, `utf16`, `spreadsheet`, `pdf`, `image`, `archive`; BOM; sniffs a comma, semicolon or tab table against plain text), `Rows`, `Lines`, `Cut`, `FormulaLike`; `profile.go`: per-column types, missing values, exact decimal sum/mean/min/max, dates, distinct and top values, the problems (`ragged_rows`, `bad_quotes`, `rows_truncated`, …); `describe.go`: `Describe`, the problems in words for the model; `workbook.go`: `ReadSheet` (an .xlsx, .xls or .ods sheet as its raw-value CSV export, then profiled as that CSV; `SheetChoice`; bounds; number, date and duration text), `xlsx.go` (Office Open XML: shared strings, number formats, merges, 1904 dates), `xls.go` (Excel 97-2003: BIFF8 records, shared strings across CONTINUE, cached formula results), `xls_crypt.go` (its RC4 encryption under Excel's default password), `cfb.go` (the compound file around them: FAT and mini FAT chains, no sector twice), `ods.go` (OpenDocument: repeats, spans, hidden sheets); `testdata/orders.csv` with known totals, `testdata/workbook.*` and the goldens of its sheets (README there) |
| `internal/artifacts` | `artifacts.go`: protocol parser and types; `workspace.go`: `.delta-agent-artifacts/` files, refs, guides, `ExportImage`/`ImagePath`, `ReadImageFile`/`ExportImageArtifact`/`RefPathFor`; `workdir.go`: `WriteIn` and `WriteBelow`, which keep to the working directory; `skillfiles.go`: `SkillFilesPath`, `WriteSkillFiles` (os.Root-confined, prunes stale files) |
| `internal/textdiff` | `textdiff.go`: `Lines` bounded Myers line diff with hunks, limits (`MaxLines`, `MaxEdits`, `MaxLineBytes`, `MaxOutput`) and a `TooLarge` reason; stdlib only |
| `internal/learnings` | `learnings.go`: `delta-agent:learnings` extraction |
| `internal/agentskills` | `agentskills.go`: read-only scan of Claude/Codex/OpenCode/Antigravity CLI skill and command folders (project and global, Claude plugins; Antigravity CLI's `.agents/skills`, `~/.agents/skills`, `~/.gemini/config/skills` and `~/.gemini/skills` are skills only and invoked as `$name`), frontmatter parsing |
| `internal/skillrepo` | `skillrepo.go`: GitHub address `Parse`/`CleanRef`/`CleanPath`, `Fetcher.Clone` (shallow `git clone`, symlinks off, no prompts, sentinel errors), `Scan` for `SKILL.md` over `os.Root` with depth/size/count caps; `ReadFiles` loads a skill's supporting files within `DefaultFileLimits` |
| `internal/agentsetup` | `agentsetup.go`: `delta-agent:agents` extraction |
| `internal/agentproposal` | `agentproposal.go`: reads the agents proposed for a project in Agent mode out of an answer; bounds them and turns Autopilot into Manage |
| `internal/projectfs` | `projectfs.go`: `CleanPath`, `List`, `Read` over `os.Root` (no escapes through `..` or links), text sniffing, 1 MiB text cap; `Classify` applies the same sniffing to bytes in memory (skill files); `SecretLooking` (`.env*` but examples, keys, keystores, credentials files, `.ssh`/`.gnupg`; by name) |
| `internal/scratchpad` | `scratchpad.go`: Claude path/slug validation, symlink-safe size/removal, streamed literal-reference scan (20,000 text files / 64 MiB text; NUL-sniffed binaries excluded); `process_linux.go`: skips the cleaner's own PID, checks visible argv for every uid plus same-user `/proc` liveness across cmdline/environ/cwd/root/exe/fd/maps, ignores zombies, and ignores permission-refused processes only when argv has no match and either their start predates the session's first run or their unbroken non-reaper ancestor chain leads to an unrelated pre-session process; non-Linux builds skip cleanup; `remote.go`: the JSON request/result of `delta-agent scratchpad-clean` and `Cleaner.CleanRemote`, which refuses a path other than the server's; `agent.go`: `CleanAsAgent` (reference scan, then the agent side through an `AgentRun`) and `RunAsAgent` (`sudo -n -u`), shared by the server and a runner |
| `internal/connectors` | `connectors.go`: the catalogue's types (`Template`, `Method`, `Field`, `Entry`, `Arg`), `Find`, `Catalog` (copies), `Template.Method` (recommended by default), `Method.Render` (defaults, toggles, patterns, `{field}` placeholders, entries left out when a field is empty or a `when` toggle is off; `ErrInput`), `Refs`; `catalog.go`: the standard services in display order and `Categories`; `validate.go`: `ValidateTemplate` (the same rules tests hold the built-ins to); `custom.go`: `CustomCatalog`, `ParseCustomCatalog`, `ValidateCustomCatalog` (the `[connections] catalog_file` JSON, strips `_msg`/`agents` and normalizes lists); `example.go`: `ExampleValues` for tests. Pure data, no I/O; the tests hold every template to Delta Agent's connection rules and keep secret fields out of URLs, arguments, descriptions and links |
| `internal/sampleproject` | stdlib only. The sample project's files (`repo/`, embedded with `go:embed all:repo`: a small Python shop with one failing test and a TODO), `Write` (copies them into a new folder, removed again on failure), `FreeDir` (`sample-shop`, `sample-shop-2`, …), `Files`; the tests run its unit tests with `python3` to keep exactly one failing. The briefs that use it live in `web/src/lib/sampleBriefs.ts`; `internal/orchestrator/sample_project.go` (`CreateSampleProject`, `markSampleProject`, `isSampleDir`) writes, commits and registers it, and `DeleteSampleProject` removes an archived one: its tasks' worktrees (forced, the sample's repository only; an orphan whose `.git` points into a folder deleted by hand through an `os.Root` on the worktree root), the folder through an `os.Root` on `<data dir>/samples`, then the rows, then the tasks' `task-scope` and `tool-calls` folders; `samplesMu` serialises it with `CreateSampleProject` |
| `internal/agentcheck` | stdlib and `internal/i18n` only. `agentcheck.go`: what the first-run setup asks each agent CLI. `Runner`/`ExecRunner` (home folder, `NO_COLOR`, stdout and stderr kept apart and capped: Codex answers on stderr), `Version` and `ParseVersion`, `Range`/`RangeFor` (the versions Delta Agent was tested with; `Range.String` prints `2.1.0–2.1.x`; `Kinds`) and `Compatibility` (`ok`, `old`, `new`, `unknown`), `CheckSignIn` (`claude auth status --json`, `codex login status`, `opencode auth list --format json`, `agy login --status`: output with `not signed in` is signed out, exit 0 signed in, any other failure unknown; only the kind of sign-in is kept, never an email, organisation or key fragment; `SignIn.MethodMsg` words the method for the panel, `server.agent.method.*`, and `SignIn.DetailMsg` the detail, `server.agent.signIn.*`; `NoSignInCheck` for a kind Delta Agent cannot check), `LoginCommand`, `Install` (install command and docs link; Antigravity CLI's official script accepts `--dir`), `Update` (the update command an old version names; OpenCode's removes npm's `opencode-ai` before installing `@opencode/cli`, Antigravity CLI's is `agy update`); `live_unix_test.go` asks the CLIs installed here with `AGENTCHECK_LIVE=1` |
| `internal/modelcatalog` | stdlib only. `catalog.go`: `Catalog` (`claudeModels`, the one list of Claude versions; `Identify` a model by its id, `Derive` a listed one from its id, name and family where those agree), `Compare` and `Newest`. `choice.go`: a stored family choice (`Choice`, `ParseChoice`, `Unresolved`) and its name (`ChoiceLabel`, the same as `web/src/lib/modelChoice.ts`; `testdata/labels.json` holds both to it). `reading.go`: what a stored choice may run (`Read`: its exact version without prefix and suffix, or the families an alias can mean), for blocks, and `OutsideClaudeLine` (certainly not of a line), for usage windows |
| `internal/i18n` | stdlib only; every package may import it (`model` does). `i18n.go`: `Define` (a server message: a `server.*` key, its English as ICU MessageFormat, a translator's note; panics on a bad one), `Message` (`Text` → English, `Msg` → `{code, params}` for a `_msg` field, `Say` → both), `Msg`, `Args`, `List` (a list as one value: items joined pairwise by a separator message of `{first}` and `{rest}`), `All`, `Lookup`, `Render`; `icu.go`: the ICU subset the server uses (arguments, `plural`, `select`, English plural rule), parsed and formatted the way intl-messageformat reads it; `catalogue.go`: `ReadCatalogue`/`EncodeCatalogue` (en.json exactly as the panel's tools keep it), `CatalogueDiff`; `i18ntest/`: `Check`, which `TestServerMessages` in `cmd/delta-agent` runs and `make messages` (with `DELTA_AGENT_UPDATE_MESSAGES=1`) turns into a rewrite of en.json's `server.*` entries |
| `internal/modules` | `modules.go`: the feature module catalogue (`Module`, `Catalog`, `Keys`, `Known`, `Normalize`) and `Set` (`All`, `NewSet`, `On`, `Keys`, `With` a project's switches). Stdlib only; imported by `config` and `orchestrator` |
| `internal/updates` | stdlib only. `updates.go`: `Manifest` (`version`, `released_at`, `release_url`, `install_url`), `Fetch`/`Load`/`ParseManifest`/`Validate`, `ParseVersion`/`Compare`/`IsNewer`, `DefaultManifestURL` (the release-injected `defaultManifestURL`); `changelog.go`: `ChangelogSection` cuts a version's `##` section out of `CHANGELOG.md`; the root `changelog.go` embeds `CHANGELOG.md` for `ReleaseNotes` |
| `internal/servetls` | `servetls.go`: HTTPS Delta Agent serves itself. `New` builds a `Setup` from `[server]`: `acme` (an `autocert.Manager` limited to `public_url`'s host, cache in `acme_dir`, `acme_ca` as the directory) or `files` (`fileCert`: loads `tls_cert`/`tls_key` at start, re-reads them on a handshake at most every 30 s when they changed, keeps the old pair when the new one does not load); `Redirect` (308 to `public_url`), `HSTS` |
| `internal/secretbox` | `secretbox.go`: `Seal`/`Open` (AES-256-GCM, `v1:` + base64 nonce and ciphertext), `ErrSealed`; `keyfile.go`: the key file, plain (32 bytes) or locked with an operator token (`platform-secrets-key/v2`, PBKDF2-HMAC-SHA512): `Inspect`, `Load` (create, lock in place or open), `LoadOrCreate`, `Relock` (keeps the slots), `RelockWithSlot` (opened with a slot instead), `ErrLocked`, `ErrWrongToken`, `SetTestKDFIterations` (test binaries only), `key_id`, `wrapKey`/`unwrapKey`; temp file + fsync + rename writes that check the file is unchanged first (`replaceKeyFileIf`, retried), `O_EXCL` create; `slots.go`: key slots, the key wrapped under an admin's password, or what a passkey's PRF extension gives, inside the locked file: `Slot`, `ListSlots`, `OpenSlot`, `OpenPasskeySlot`, `PutSlot` (only for the key the file holds), `DropSlots` (keeps the last slot of a tokenless file, `ErrLastSlot`), `ErrNoSlot`, `ErrKeyMismatch`, `ErrNotLocked`; `Describe`/`KeyInfo`, `LockWithSlot` (lock with slots alone), `DropToken`, `WrapToken`, `Generate`, `ErrPasswordsOnly` |
| `internal/speech` | stdlib only. `speech.go`: `CheckWAV` (16 kHz mono 16-bit PCM, `MaxSeconds`), `Transcribe` (multipart `file`, `response_format=json`, `temperature=0`, optional `model`/`language`/bearer key; no redirects, 1 MiB answer), `Clean` (silence markers, whitespace, `MaxText`), refusals reduced to one line without the URL; `ErrAudio`, `ErrTooLong`, `ErrFailed` |
| `internal/subtasks` | `subtasks.go`: `delta-agent:subtask` extraction, key normalization |
| `internal/issues` | `issues.go`: `delta-agent:issue` extraction, priority/label parsing, proposal fingerprints |
| `internal/issuetracker` | `Client` interface and the GitHub REST, GitLab v4, Linear GraphQL and Jira Cloud v3 clients (`github.go`, `gitlab.go`, `linear.go`, `jira.go`; comments in `comments.go` and `jira_comments.go`); stdlib + model only. `live_test.go` runs one issue through a real tracker when `ISSUETRACKER_LIVE_<PROVIDER>_REPO` and `_TOKEN` are set (scratch repositories only) |

## Frontend tree

```
web/public/                copied as is to the build root
  sw.js                    service worker: Web Push, notification clicks and the
                           answer buttons of a needs_input push (POST /answer
                           with the dialog id); no fetch handler, no cache
                           (served no-cache)
  manifest.webmanifest     installable app (iOS needs it for push), icons and badge
web/src/
  main.tsx                 React root; registers the service worker, loads the
                           message catalogue (initI18n) before the first render
  i18n/index.tsx           t() / tRich(), MessageKey (keys of en.json), the UI and
                           format locales, lazy translation chunks, Astryx's
                           catalogue per locale (ASTRYX_CATALOGUES), initI18n
  i18n/locale.ts           negotiateLocale, formatLocaleFor (UI language in the
                           browser's region), withNumberMarks (money in the marks
                           of plain numbers), PSEUDO_LOCALE en-XA; no imports
  i18n/catalogue.ts        entry shapes, messageSignature (arguments a message
                           asks for), pseudoMessage; no local imports
  i18n/messages/en.json    the source catalogue (FormatJS JSON, ICU messages);
                           <tag>.json beside it is a translation. The build
                           strips descriptions (vite.config.ts). Its server.*
                           entries are the server's (internal/i18n), written
                           by `make messages`; serverText() words them
  i18n/glossary/<tag>.md   a translation of docs/glossary.md (none yet),
                           loaded with the catalogue (translatedGlossary)
  App.tsx                  shell, auth gate, mode choice, Work project gate, shortcuts
  lib/modes.ts             entry rules and return addresses, tab-local Agent drafts
                           and the outbox of unconfirmed sends
  lib/agentGroups.ts       where each agent of Agent mode's list stands (one row
                           each, in a person's group or in none), the counts of
                           threads that need the person and a row's project
                           names (npm test). Closed groups and the closed
                           section are kept in localStorage
                           platform.agentGroups[.<user id>], keys only
  lib/agentSetup.ts        agents proposed for a project, no React: which screen
                           shows, what is approved, the draft (npm test)
  lib/agentChat.ts         Agent chat rules, no React: thread names, turns (a
                           retried question folds into one), the history a turn
                           sends (sentHistory), suggested answers,
                           cited sources, send and turn failures (npm test)
  lib/chatChoice.ts        what a chat runs on, no React: model names, the other
                           accounts to offer, refusal codes (npm test)
  lib/agentSend.ts         sends that outlive the page: the outbox, idempotent
                           resend by client ID, the opener a send returned
  lib/oneAtATime.ts        one send at a time: a double-clicked answer goes once
  lib/agentProposals.ts    filing a reply's recommendations, no React: drafts,
                           undo window, per-key outcomes and retry, eligible
                           projects, filed states, the filing store with its
                           clock and requests injected (npm test; recommendations
                           themselves are parsed in agentChat.ts)
  lib/glossary.ts          Help's glossary: docs/glossary.md with the UI
                           locale's translation laid over it (glossaryGroups,
                           glossaryEntry, helpName, searchGlossary, ROUTE_HELP)
  lib/glossaryParse.ts     the glossary format: parseGlossary ({#id name="…"}
                           headings), mergeGlossary, glossaryProblems; no
                           local imports (i18n-check and npm test load it)
  lib/router.tsx           history router + matchRoute
  lib/namedAgents.ts       archived agents' address, the guided setup's address, movedPath
                           (the retired /agents and /agents/:id forward there)
  lib/astryx.tsx           AstryxRoot (theme + colour mode, router links and the
                           locale for Astryx), TextInput re-typed with maxLength and list
  astryx-themes.ts         generated by `astryx theme add` (do not edit)
  themes/signal-box/       signalBoxTheme.ts (the Astryx theme, mirrors tokens.css)
                           + generated signal-box.css/.js (`npm run theme:build`)
  lib/project.tsx          ProjectProvider / selected project
  lib/setup.ts             SetupProvider, useSetup, per-account step and first
                           task guide. Work opens components/SetupWizard.tsx at
                           /work/setup, TaskDetail renders
                           components/FirstTaskGuide.tsx on that task
  lib/workTour.ts          the tour of Work after the first setup: its stops,
                           less those of modules that are off; SetupState.tour
                           holds the place. components/WorkTour.tsx walks them,
                           components/TourSpotlight.tsx dims the page and lights
                           the element a stop names (its data-tour value),
                           lib/spotlight.ts places the card
  lib/modules.ts           feature modules: moduleOn(project, key), useModules();
                           the rail, tab bar, palette, shortcuts, New task dialog
                           and App's ROUTE_MODULE read it; components/ModuleSettings.tsx
                           is Settings › Modules, components/ModuleOff.tsx the
                           empty state of a switched-off page
  lib/serverEvents.tsx     per-event SSE hub (ServerEventsProvider, useServerEvents)
  lib/glossary.ts          docs/glossary.md read at build time (`?raw`): parseGlossary,
                           glossaryEntry, searchGlossary, ROUTE_HELP (route → entry)
  lib/help.tsx             HelpProvider/useHelp: open Help at an entry or the shortcuts
  lib/reportProblem.tsx    ReportProblemProvider/useReportProblem (null for a viewer and
                           outside the project shell)
  lib/issueForm.ts         the tracker's prefilled issue form: issueFormUrl, issueFormFits
                           (both in step with internal/bugreport), issueForm (as much
                           text as the link can carry)
  lib/api.ts               typed client mirroring docs/contracts/api.md
  lib/mock.ts              fixtures and mock fetch for ?mock=1 and the demo
                           (?demo=1); ?first-run=1 starts with no project and no
                           agent enabled (setup), ?auth=1 with the token
                           gate, ?runtime-down=1 with the runtime unreachable
                           (=missing, =old: a herdr that cannot be used),
                           ?many-projects=1 with thirty projects.
                           Made-up people and paths only (/home/dev)
  lib/mockLoader.ts        loadMock/loadedMock: lib/mock.ts as a chunk of its own,
                           fetched only in mock mode (api.ts, useEventStream, main)
  lib/demo.ts              the demo: TOUR_STOPS (the guided tour's stops, paths
                           into the fixtures), useDemoTour/openTour/closeTour/
                           goToStop in sessionStorage, enterDemo/leaveDemo,
                           canLeaveDemo (not in a `npm run build:demo` build),
                           demoScopedKey (the demo's own localStorage keys);
                           components/DemoBar.tsx is the demo notice and tour
  lib/sampleBriefs.ts      the sample project's practice briefs (fix, discount,
                           report) and isSampleProject; SetupWizard's first task
                           and components/SampleBriefs.tsx on the dashboard use them
  lib/mockHealth.ts        mock of Settings › Health (/api/health/checks, /api/health/fix)
                           and the dashboard's health summary
  lib/mockUpdates.ts       mock of the release check and What's new (/api/updates*),
                           `?whats-new=1` opens unseen notes, admin-only check
  lib/push.ts              Web Push in this browser: availability (secure context,
                           iOS home-screen app), enablePush/disablePush, the
                           service worker registration, notification-click routing
                           (usePushLocal store; device id in localStorage)
  lib/mockPush.ts          mock of /api/push and /api/notifications/held (devices
                           owned in the accounts preview)
  lib/mockNotifyPeople.ts  mock of /api/me/notifications, /api/waiting and the
                           task watch routes
  lib/modelPreferences.ts  a person's orders and blocks as Settings edits them: scopes,
                           moves, `modelsOf` (families over all platforms), when a
                           usage reading is too old (`freshReading`);
                           lib/preferenceBlocks.ts words a picker's mark and notice,
                           hooks/usePreferenceBlocks.ts reads the blocks for a project
  lib/mockModelPreferences.ts  mock of /api/me/model-preferences and the menus' marks
  lib/taskChoice.ts        what the task page says of a choice Delta Agent made;
                           lib/mockTaskChoice.ts mocks `choose` on task creation
  lib/quietHours.ts        quiet hours as a person reads and edits them: summary,
                           draft, checks (the server's and a person's own)
  lib/viewer.tsx           who is signed in: ViewerProvider/useViewer
                           (user, role, accounts, signOut, refresh), canOperate,
                           isAdmin, useUserNames (the account directory by id),
                           usePeople (enabled accounts, the issue assignees);
                           ProjectViewerProvider narrows the role to the open
                           project for a limited person
  lib/projectAccess.ts     project membership: isLimited,
                           roleInProject, grantRoles, capGrants
  lib/sandboxPlan.ts       a change between sandbox and host without words: groups, open
                           choices (npm test); lib/sandboxMove.ts has the words
  lib/mockSandboxMove.ts   the mock's preview and move, per state of a project
  lib/mockUsers.ts         mock of /api/auth/login|logout, /api/users and /api/me;
                           ?accounts=1 previews a team, &role=operator|viewer
  lib/subtasks.ts          open-subtask states, the per-state tally, lamp aspects,
                           familyLamps (the eight a large family shows),
                           MAX_HANDBACK_SUBTASKS (outcomes per message),
                           nestUnderParents and treeRows (the delegation tree of
                           the dashboard's Running list and the Tasks list; lines
                           in components/TreeLines.tsx)
  lib/format.ts            every date, relative time, number, percentage, duration
                           and cost, in the format locale (cached Intl formatters);
                           COST_CURRENCY; the shared labels (task status, queue
                           holds, schedule cadence, background jobs) as messages
  lib/{artifacts,knowledge,notifications,shortcuts,terminalText,scheduleEvents,clipboard}.ts
  lib/skills.ts            /name under the caret, fuzzy ranking, requested-skills split
  lib/skillGroups.ts       skill groups: case-insensitive bucketing, "Ungrouped" last,
                           group-name suggestions, per-project collapsed-state keys
  lib/images.ts            image limits, `## Attached images` split/render, paste/drop helpers
  lib/review.ts            review comments: patch parsing with line numbers, per-task
                           localStorage, outdated detection, the composed review message
  lib/requestProvider.ts    Open PR / Open MR: GitHub, GitLab or Azure DevOps wording,
                           CLI and command names, URL → provider, and the
                           per-repository remembered choice
  lib/voice.ts             dictation in the browser: microphone capture through an
                           AudioWorklet into memory, levels for the button, 16 kHz
                           WAV encoding, consent per destination (localStorage)
  lib/readAloud.ts         Read aloud: Markdown to speakable text, sentence chunks,
                           on-device voices only (localService), one shared playback
  lib/mockThreads.ts       mock of /api/threads: owners, idempotent sends, streamed
                           drafts, stop and continue, the global pause
  lib/mockChatChoice.ts    mock of what a chat runs on: choices, the automatic
                           one, refusals (npm test)
  lib/mockProjectActions.ts  the mock's create_project: when it asks, a clone
                           that runs on, stops or fails (npm test)
  lib/settingLinks.ts      ?setting= links to one setting, which its page opens
  lib/mockTaskActions.ts   the mock's actions on tasks: when a start asks, what
                           is refused, the demo's own tasks (npm test)
  lib/mockBakeOffActions.ts  the mock's create_bake_off and keep_bake_off: what
                           the cards show, a changed contender (npm test)
  lib/mockCheckActions.ts  the mock's run_checks, propose_check and save_rubric:
                           who may, what a card shows, a changed one (npm test)
  lib/mockCheckoutActions.ts  the mock's pull, branch switch and clean-up by an
                           agent: what a card shows, a changed one (npm test)
  lib/mockAutomationActions.ts  the mock's schedules and triggers by an agent:
                           which ask, what a card shows, a changed one (npm test)
  lib/startOptions.ts      the options of a task an agent starts, as its card
                           reads and changes them
  lib/mockStartOptions.ts  the mock's checks and names of those options, and the
                           start they become (npm test)
  lib/mockAgentLimits.ts   the mock's limits of an agent: defaults, which one a
                           start has reached, a page of activity (npm test)
  lib/mockAgentFinish.ts   the mock's finish_task and close_task: each condition,
                           the refusal on the task, the demo's finished and
                           closed ones (npm test)
  lib/mockTaskPush.ts      the mock's push of a branch: what holds it back, what
                           goes out (npm test)
  lib/mockMergeFollow.ts   the mock's merged tasks: the preview, closing them, one
                           kept open
  lib/agentPlans.ts        a plan's outline: moving, removing and adding items, the
                           circle, what an edit sends, progress (npm test)
  lib/mockAgentPlans.ts    the mock's plans: the server's checks, one approval, a new
                           project, starts as blockers finish (npm test)
  lib/mockPlanDemo.ts      the demo's plans: what it drafts, two threads with one
  lib/codeReferences.ts    `path:line` in an agent's words: which links are places
                           in the code and are shown as text (npm test)
  lib/mockCodeQuestions.ts  the mock's questions about the code: the demo's tasks and
                           thread, the brief, the answer and its news (npm test)
  lib/mockSensitiveActions.ts  the mock's change_protected_branches: proposed,
                           accepted, refused when the list moved
  lib/mockTaskDecisions.ts  the mock's decisions about a task, compared again on
                           acceptance, and its recommendations (npm test)
  lib/requestAdvice.ts     which recommendation belongs to the request on screen,
                           and which event settles it (npm test)
  lib/mockCredentialActions.ts  the mock's save_secret and save_connection: the
                           card, the typed values, saving through the mock's routes
  lib/mockDeleteActions.ts  the mock's deleting from a card (npm test)
  lib/deleteActions.ts     what such a card holds, and when it asks to type a name
  lib/mockAccessActions.ts  the mock's changes of what agents do without asking:
                           an agent's rules, permissions, dialog rules (npm test)
  lib/protectedBranches.ts  the branches no agent merges into: reading the field
                           of a project, those of an agent's projects (npm test)
  lib/mockFollowUps.ts     the mock's automatic turns: gathering, the pause, the
                           caps, and the demo's threads with task cards (npm test)
  lib/mockInboxDemo.ts     the demo's threads that fill the inbox, and those of
                           ?threads= (npm test)
  lib/threadInbox.ts       the inbox: its sections, rows held in place, how many
                           show, the lamp of a reason (npm test)
  lib/taskCards.ts         which action in a thread carries a task's card, what
                           changes it, and which requests wait (npm test)
  lib/taskRequest.ts       what a finished task's card leads with: open, review or
                           merged request, and the agent's check after it (npm test)
  lib/taskDone.ts          what Mark done has to ask first, and whether a task can
                           be merged; for the task page and the card (npm test)
  lib/mockAgentNotes.ts    the mock's notes of Agent mode: the list, the switch,
                           when saving waits, what a turn uses (npm test)
  lib/mockAgentSetups.ts   mock of agents proposed for a project: the server's
                           rules, words in the goal that make a step fail
                           (npm test)
  lib/agentReports.ts      report rules, no React: section order, Markdown for
                           copy and the .md download, file names, the basis
                           summary and its gaps, missing evidence (npm test)
  lib/mockReports.ts       mock reports: the server's limits and refusals,
                           streamed drafts, revisions kept for the tab, demo
                           reports with a lost Work source
  lib/agentSchedules.ts    a thread's schedules, no React: state, form draft and
                           its checks, what the runs will read (npm test)
  lib/mockAgentSchedules.ts  mock schedules: the server's checks and limits, Run
                           now as a streamed turn; its clock starts nothing
  lib/workSources.ts       Work sources rules, no React: ranges, cite targets of
                           reachable projects, cite links in replies (npm test)
  lib/timeZone.ts          a person's timezone, no React: the account's choice,
                           else the browser's; the Settings anchor (npm test)
  lib/mockSources.ts       mock Work sources: selection checks, re-checked access,
                           assembled turn records and the demo cited answer
  lib/mockThreadFiles.ts   mock of a thread's files: a small CSV/text reader with
                           the server's refusals and problems, seeded demo files
  lib/fileInputs.ts        file citations in replies, formula-safe copy of a preview,
                           the default sheet of a workbook
  lib/mockAgentReplies.ts  the demo agent's made-up replies (brainstorm, report,
                           analyse, long, fail, limit, sign in, turned off,
                           sandbox) and seed threads
  lib/mockPullRequests.ts  mock of the Pull requests page: seeded requests per
                           provider and state, cached and slow status reads
  lib/connectors.ts        the connection catalogue's client rules (mirrors
                           internal/connectors): field checks, defaults, guide
                           links, the wizard's preview; the mock renders with it
  lib/mockConnectorCatalog.ts  a slice of the catalogue for the mock
  lib/files.ts             file pane helpers: markdown check, unsupported-type message,
                           relative markdown link resolution, gutter line numbers,
                           git decorations (status per row, folder roll-up, letters)
  lib/theme.ts             light/dark/system preference, useTheme (pre-paint copy in index.html),
                           useAppliedTheme (observes data-theme for Mermaid)
  lib/remarkAlerts.ts      remark plugin: `> [!NOTE]`/Obsidian callouts/`> **Warning:**` → data-alert
  hooks/useApi.ts          fetch + refresh/poll helper; `scope` drops data on a project switch;
                           skips `setData` when the response is unchanged
  hooks/usePhone.ts        whether the page has the phone layout (≤720px), for what CSS cannot do
  hooks/useDebounced.ts    debounced value with a max wait
  hooks/useCollapsedGroups.ts  collapsed group keys, optionally kept in localStorage
  hooks/useWaitingThreads.ts   the threads that need the person, of every agent: one read for the mode switch and a thread's way back
  hooks/useEventRefresh.ts event-filtered, debounced refresh nonce for useApi; resync always counts
  hooks/useEventStream.ts  SSE client, connection status; frames go to the event hub
  hooks/useTask.ts         task/conversation state; pages the conversation and
                           reacts to each event through useServerEvents; message.appended
                           only reads the conversation after its cursor
  lib/eventRouting.ts      which SSE types/ids each read follows
  lib/sameResponse.ts      structural response comparison for useApi; sameMessage for MessageBlock
  lib/openQuestions.ts     questions Codex asked in passing: read from the conversation, which are open, the answer's text
  hooks/useImageAttachments.ts  pending images: upload on add, previews, abort on remove
  hooks/useClock.ts        the shared one-second clock: useClock(read) renders only when
                           read's result changes (components/Ago.tsx: Ago, ClockText)
  hooks/{useToasts,useNow,useTaskNotifications}.ts
  components/              shell + dialogs (see below)
  pages/agent/             Agent chat: ChatPane (one thread or the new-chat
                           screen on Astryx ChatLayout: composer, stop, notices,
                           scroll memory), ChatTurn (messages, Markdown replies,
                           sources, SuggestedAnswers: one press sends, retry, a stopped
                           reply's Continue, Read aloud),
                           WorkSources (chips, dialog, cite links, what a
                           turn used), ThreadList (the inbox: threads
                           of all agents by state, a row's menu),
                           useGoToWaiting (an opened thread goes to what
                           waits in it), ThreadAgents (the person's
                           agents: list, dialog with linked projects,
                           upgrade notice, sharing), AgentSetup, AgentSetupReview,
                           AgentSetupProblem (agents proposed for a project),
                           SharedAgent (someone
                           else's agent: its dialog, the notices of changed
                           instructions and of a read-only thread),
                           DeleteThread (the one question before a thread
                           goes, with its notes, and the delete),
                           AgentGroups (that list in groups,
                           the dialogs of a person's own group),
                           ChooseSetupProject (which project to set up agents
                           for),
                           ChatModel (the account, model and effort of
                           a chat: button, dialog, notice, the note by a reply,
                           an agent's default),
                           AgentAutonomy (the level
                           and the General agent's dialog), AutopilotRules
                           (under it: what an agent may finish by itself, when,
                           and the protected branches), CloseTasks (the switches
                           to let an agent close tasks and issues, with their
                           conditions), Judgement (the agent's reason),
                           ReopenTask (takes such a close back), AgentLimits (the
                           five limits, the pause and its notice), AgentActivity
                           (what an agent did, by project), AgentActions (what
                           a turn changed in Work, cards to accept, undo),
                           IssueChange (their words and parts for issues),
                           TaskAction (their words and parts for tasks),
                           CheckoutAction (those for a project's main checkout),
                           AutomationAction (those for schedules and triggers),
                           StartOptions (the options of a start on its card, and
                           the dialog to change them),
                           TaskCard (a started task, live: review, Approve,
                           Ask for changes, Merge, Retry), TaskRequest (its pull
                           or merge request, and what follows on the merge),
                           ThreadTasks (follows every started task, for the next two),
                           WaitingRequests (what they ask, sandbox questions too,
                           above the message
                           box), TaskBar (all of them beside the chat, or in a
                           sheet: the list, one task with TaskCard's body),
                           LimitStops (beside it: tasks a usage limit stopped,
                           by limit: switch, choose, wait), useSettled,
                           TaskLink,
                           ProjectAction (the card of a new project, its
                           running clone, the offer of New agent),
                           PlanOutline (a plan: the outline to edit, approve or
                           discard), PlanEditors (its forms), PlanProgress
                           (how an approved one stands, what waits and why),
                           NoteAction (the card and line of a saved note),
                           SettingsAction (a change of settings or limits),
                           ProtectedBranchesAction (a change of protected
                           branches: a sensitive action),
                           TaskDecisionAction (the four decisions about a task
                           that only the person makes),
                           RequestAdvice (what the agent recommends, under the
                           request and at its turn),
                           CredentialActions (a secret or connection, and the
                           fields for the values only the person has),
                           DeleteAction (deleting, with a checkbox for each item),
                           AccessActions (how far an agent goes, the permissions
                           of a project, a dialog rule),
                           AgentNotes (a person's notes with an agent: the
                           list, the switch, copy to project memory),
                           Dictation (microphone
                           beside Send, recording strip, consent dialog, Esc
                           to discard), FileInputs (attach, sheet picker,
                           file chips, Inspect, file sources), ProposalDrafts
                           (File in Work: drafts, undo, preview, filed issues
                           followed back; one report action at a time) and
                           proposalStore (the tab's drafts and the undo timer,
                           outliving the page), ReportList (the Reports
                           dialog), ReportPane (a report: basis, sections with
                           edit and refine, history and restore, copy,
                           download, one action into Work), Schedules (the
                           Schedules dialog, its form, Settings › Agent
                           schedules)
  pages/                   AgentHome (thread list + ChatPane or ReportPane), Dashboard, WaitingOnMe, Tasks, TaskDetail, BakeOffs (the list),
                           BakeOff (one comparison), ArchivedAgents
                           (Settings › Archived agents, /settings/archived-agents),
                           Automations, Insights, AcrossProjects, Library, Artifacts,
                           ArtifactDetail, Settings,
                           PullRequests (statuses read 3 at a time, Open / Merged or closed)
  pages/taskDetail/        the task page's parts: TaskDetail.tsx keeps state, effects
                           and layout; TaskHeader (meta line, tabs, primary action,
                           usage-limit notice), PhoneBar (a phone's title row and
                           its one bar with every control), Timeline, RailPanels, ChoiceRow (Why
                           this model), SubtaskPanels, WorktreePanels,
                           parts (MetaRow, ClockMetaRow, SpendPausedNotice, skeleton), the dialogs
                           (ConfirmDialogs, WorktreeConfirmDialog, PullRequestDialog,
                           FollowupDialog), MarkDone (the questions before a task is
                           done; for a task's card in a thread too), actions.ts (the
                           More menu), handlers.ts
                           (action toasts), hooks.ts (page hooks with no UI text)
  styles/                  layers.css (cascade layer order), tokens.css, base.css, shell.css, dashboard.css,
                           task.css, lists.css, overlays.css, projects.css,
                           review.css, checks.css, settings.css, artifacts.css,
                           controls.css, files.css, insights.css, bakeoff.css,
                           pullrequests.css
```

Component groups:

- Shell/navigation: `Rail`, `TopBar`, `NotificationBell`, `KeyHint`, `Icon`, `Toast`, `EmptyState`,
  `Skeleton`, `StatusPill` (its tooltip is the status's meaning), `AuthGate`
  (username and password with accounts, the operator token beside or instead;
  `OperatorTokenKeep` after the very first sign-in), `OperatorToken` (the token
  shown once, and the dialog that makes a new one),
  `AccountSettings` (Settings › Your account and Settings › Users),
  `HelpPanel` (Help: the glossary and, in `ShortcutsSheet`, the shortcuts),
  `PageHelp`/`PageTitle` (a page's h1 and its help button), `GlobalSearch`,
  `FilesPane` (right-hand project file tree), `BranchSwitcher` (its branch
  bar) and `FileViewer` (its overlay, also used for a skill's supporting files).
  `PanelTabs` is every tab strip: Astryx TabList in the tabs pattern, where an
  arrow key, Home or End selects as it moves; each `Tab` names its panel.
- Tasks: `NewTaskDialog`, `EditTaskDialog` (edit a queued task, rename any other),
  `CodeQuestion` (the mark of a question about the code, what was read and how it
  ended; for the task page, the lists and the card),
  `AgentAccountFields` (account and platform pickers shared by New task, Edit
  task, Start issue and bake-off contenders; `lib/agentAccounts.ts` holds the
  account visibility, default platform, model rules and layer inference),
  `AgentModelFields` (families, versions and effort; `lib/modelChoice.ts` reads
  and names a stored family),
  `QueueHoldChip` (dashed "Waiting for reset at …" chip on a
  usage-held queued task; labels from `queueHoldLabel` in `lib/format.ts`),
  `SwitchTaskDialog` (subscription and model picker for a task that hit a usage
  limit, opened from the task notice or More menu), `BriefBox`, `Composer`, `SkillMenu`, `Conversation`, `MessageBlock`,
  `StepRun` (a phone's folded row of tool calls, output and thinking),
  `BackgroundJobs` (above the composer; on a phone a lamp in the bar and a dialog), `OpenQuestions`,
  `Markdown` (+ `MermaidDiagram`, lazy-loaded, and `MermaidViewer`, its enlarged view), `ApprovalBar`, `Dialog`, `TerminalDrawer`, `DiffBlock`,
  `TaskChanges` (Changes tab, review bar) with `ReviewDiff` (per-file diff, line and file
  comments), `RunsInField` (sandbox or host for a new project, nothing chosen
  beforehand, with the reason where the sandbox cannot start), `SandboxMoveDialog` (the
  preview of a change between them) and `SandboxField` (its state, buttons and
  history in the project's settings), `SandboxQuestions` (the cards of what a sandboxed task asks, with
  their answers, and the chip), `ConnectionTools` (what sandboxed tasks may do with a
  connection: the line on its row and the dialog with a setting per tool), `LineDiagram`, `SubtaskLamps` (a parent's small family lamps on
  the dashboard's running list and the Tasks list).
- Insights: `InsightParts` (the shared table, view toggle and week axis) and
  `SpendChart` (the Recharts stacked weekly bars shared by Insights and the
  All projects dashboard). On the All projects dashboard `PlatformSpendControls`
  (Spend limits: budgets against spend, early-warning callout, policy form)
  sits above `ProjectCostControls`; both read and write amounts with
  `lib/money.ts`, in the format locale's number marks (`localNumberMarks`).
  Both show subscription work apart and link to `AgentBillingSettings`
  (Settings › Subscriptions › Advanced › Billing: a mode per agent account).
  `SubscriptionPlans` and `AgentAppsRow` (`AgentPlatforms.tsx`: the plans with
  Add and Remove, and under Advanced the apps' versions),
  `OtherModelsSettings` (Advanced: another subscription's models per app, asks
  for the key first; `lib/modelMenu.ts` groups them in the model select).
  `ModelPreferenceSettings` (Settings › Subscriptions › Your order and blocks: the person's
  order and blocks per scope, with each subscription's usage),
  `AgentAccountDefaults` (Settings › Subscriptions › Advanced › Account defaults:
  each account's default platform, model and effort).
  `AgentLoginSettings` (Settings › Subscriptions › Advanced › Sign-ins, above Billing)
  lists each agent account with the sign-in Delta Agent holds for it and, per
  runtime, where its runs sign in; its dialog stores an API key (write-only),
  and a row with an older version's token says when it goes and what to do.
- `AgentModeNotice`: says above Agent mode that it is not finished, until
  dismissed in this browser.
- Archived agents/library: `NamedAgentsNotice` (told once per person and
  project where named agents went), `KeptSettings` (the settings an automation
  or task kept, with Remove), `Instructions` and `Readout` (read-only text and
  facts), `ProfileAvatar/Chip`, `SkillDialog` (with `SkillFiles`,
  a GitHub skill's read-only file list), `SkillGroups`
  (collapsible group headings for the library and the skill pickers),
  `MemoryDialog`, `LearningInbox`, `RubricDialog`, `RubricReview`,
  `ChecksPanel` (task rail checks, lamps, send failure), `LibraryChecks` (+ `CheckDialog`),
  `DialogRulesField` (Project settings → Approval rules, saved row by row),
  `AllowRuleDialog` (a rule from the approval bar's waiting request;
  shapes, suggestions and the coverage preview in `lib/dialogRules.ts`),
  `ImportDialog`, `AgentModelFields`, `CapabilityBadges`, `UsageLimits`,
  `NotificationSettings` (Settings → Notifications: this device's push,
  in-tab alerts, desktop alerts routing, push devices, destinations, quiet
  hours, link URL, what is held with Send now, the delivery log),
  `NotificationRouting` (events, projects (`ProjectsField`, also used by the
  desktop alerts), digest and quiet-hours fields shared by destinations and
  devices),
  `WebhookDelivery` (destination list with per-destination test, the six
  formats, edit/add/remove/reset through live settings, delivery log with
  filters and Redeliver), `LiveSettings` (Settings → Server editable rows and the Runtime backend switch, source tag,
  reset, retention confirm with **Back up now**, "restart to change" tag, recent
  changes), `UpdateSettings` (Settings → Updates: opt-in release check, **Check
  now**, current/latest status, upgrade command and restart note, **What's
  new** dialog with the embedded release notes), `DataSettings` (Settings → Data: database and backup paths, **Back
  up now**, JSON export download, the backup table with download, delete and the
  copied `delta-agent restore` command, restore steps; `BackUpNowInline` for
  confirm dialogs), `HerdrProblem` (the notice for a missing or old herdr, its install link and `UseHostButton`), `HostBuild` (Settings → Runtime: the host's build row and the caution
  while it runs other code than the server; the rail footer says the same),
  `HealthPanel` (Settings → Health: the checks of `delta-agent doctor`, problems
  as cards with what they mean and the fix (command with copy, server fix
  button, link), all checks by group, logs with copy and a `tail -F` line,
  facts, **Download diagnostics**, **Report a problem**; the rail footer links here with the count),
  `ReportProblemDialog` (Report a problem: title, what happened, the task and
  conversation opt-ins, **Download bundle**, the prefilled issue form or the
  text to copy; opened from Help's footer, Settings → Health and a task's menu),
  `ErrorText`/`ErrorDetails` (a failure in plain words with the raw error
  behind Details; error toasts use `ErrorDetails` through `errorDetailFor`),
  `Credentials` (connection and secret panels and dialogs shared by the
  Connections page and Settings: `ConnectionsPanel`, project `SecretsPanel`,
  `SharedSecretsPanel`, and `CredentialSettings`, the self-fetching Settings →
  Connections and Secrets sections; `ShareSummary`), `RegistryLogins`
  (`RegistryLoginSettings`: Settings → Registry logins, the logins private
  devcontainer features are downloaded with, and their dialog), `ShareField`
  (the "Shared with" choice and `shareInput`), `ConnectionCatalog` (`ConnectionCatalogDialog`: the "Add
  a connection" catalogue with search and category filters, and the guided
  setup wizard: overview and method, credentials with the setup guide, name
  and sharing, review; a custom connection opens the hand-written form),
  `ServiceIcon` (each catalogue service's logo, from Simple Icons and drawn in
  ink, or a plain glyph from `Icon`; the template's letter mark otherwise).
- Projects/automation/artifacts: `ProjectSwitcher/Dialog/SetupDialog/Onboarding`,
  `ProjectsDialog`, `FolderBrowser`, `CloneRepository` (the clone's fields,
  progress and `useCloneJob`, for New project and the setup wizard; its
  `ParentFolder` is also a new folder's), `ScheduleDialog`,
  `ScheduleCalendar` (times, days, zone, missed runs and next runs, shared with
  the Agent schedules' form), `TemplateManager`,
  `ArtifactDialog/Picker`, `ArtifactHistory` (versions, sandboxed old version,
  escaped diff, restore), `SaveAsMenu`, `ImageAttachments` (attach button,
  pending strip, thumbnails, paste/drop).

No frontend test runner is configured. Use `npm run typecheck`, `npm run
build`, `npm run dev:mock`, or a headless browser check.

## Find it fast

| Question | Answer |
| --- | --- |
| Where is the route list? | `internal/api/server.go` `routes()` |
| Where are HTTP errors classified? | `internal/api/server.go` `writeError` (its `hint` from `errorHint` in `health_checks.go`); the UI's plain words in `describeError` in `web/src/lib/api.ts` |
| Where are the system checks (doctor, Settings › Health)? | `cmd/delta-agent/doctor_checks.go` (`runChecks`), types and printing in `internal/health`, API in `internal/api/health_checks.go`, UI `web/src/components/HealthPanel.tsx` |
| What goes in a bug report, and what is taken out? | `internal/bugreport` (`Write`, `Redactor`, `ReadTask`), `cmd/delta-agent/bugreport.go` (`delta-agent bug-report`), `internal/api/support.go`, `web/src/components/ReportProblemDialog.tsx` |
| Where is auth/origin/host logic? | `internal/api/auth.go` `guard` (`publicHosts`/`publicOrigins` add `[server] public_url`); agent limits in `internal/api/caller.go`; roles in `internal/api/roles.go` |
| Where is remote access (public URL, HTTPS, the refusal, the container)? | `internal/config` (`[server]` keys, `CheckExposure`), `internal/servetls`, `runServe` in `cmd/delta-agent/main.go`, `cmd/delta-agent/{token,config_cmd,doctor_remote}.go`, `Dockerfile`, `deploy/` (`compose.yaml` own HTTPS, `compose.proxy.yaml` loopback for a proxy or tunnel, `compose.tailscale.yaml`), `.github/workflows/release.yml` + `scripts/publish-image.sh` (publishing the image), `docs/guides/remote.md` (recipes: Delta Agent HTTPS, reverse proxy, SSH tunnel, Cloudflare Tunnel, Tailscale, trusted LAN) |
| Where are user accounts? | `internal/userauth` (hashes, tokens, roles), `internal/store/user.go`, `internal/orchestrator/users.go`, `internal/api/{users,roles,membership}.go`, `internal/store/project_member.go`, `internal/orchestrator/project_access.go`, `cmd/delta-agent/users.go`; UI `web/src/components/{AuthGate,AccountSettings,ProjectAccessField}.tsx`, `web/src/lib/{viewer.tsx,projectAccess.ts}`; passkeys and single sign-on in `internal/{webauthn,oidc}`, `internal/orchestrator/{passkeys,oidc_sign_in,sign_in_flows}.go`, `internal/store/sign_in.go`, `internal/api/sign_in.go`; UI `web/src/components/SignInMethods.tsx`, `web/src/lib/{webauthn,passkeys}.ts` |
| Where does a notification find its person? | `internal/orchestrator/notify_people.go` (`audienceFor`, `Person`, `DesktopAlertFor`), `notify_channels.go` (`dispatch`), `waiting.go`; store `internal/store/notify_people.go`; UI `web/src/components/{MyNotifications,TaskWatch}.tsx`, `web/src/pages/WaitingOnMe.tsx` |
| Where is the schema? | `internal/store/migrations/*.sql` |
| Where is a task started? | `internal/orchestrator/run.go` `startTask` |
| Where is the shared-checkout snapshot? | `internal/orchestrator/run.go` `snapshotCheckout`, `internal/worktree/snapshot.go` |
| Where are branches listed, merged and cleaned up? | `internal/orchestrator/branches.go`, `internal/worktree/branches.go`, `internal/api/branches.go` |
| Where is a pull or merge request opened? | `internal/orchestrator/pullrequest.go`, `internal/worktree/pr.go`; without the dialog `internal/orchestrator/publish.go`, `internal/worktree/push.go`; dialog in `web/src/pages/taskDetail/PullRequestDialog.tsx` with `web/src/lib/requestProvider.ts` |
| Where are request statuses (review, comments, CI) read and cached? | `internal/worktree/prbatch.go` (batched calls), `prstatus.go` (per provider), `internal/orchestrator/pullrequests.go`, `internal/api/pullrequests.go`; UI `web/src/pages/PullRequests.tsx` |
| Where is context composed? | `internal/orchestrator/knowledge.go` `composeTaskContext` |
| Where is the queue limit enforced? | `internal/orchestrator/queue.go` |
| Where is the admission order? | `internal/store/queue.go` `queueOrder`; reorder in `internal/store/task_edit.go` `ReorderQueue`; UI in `web/src/pages/Dashboard.tsx` (`moveQueued`, Shift J/K) |
| Where is a task edited or deleted? | `internal/orchestrator/task_edit.go`; store side `internal/store/task_edit.go` |
| Where is resume decided? | `internal/orchestrator/capabilities.go` `resumeCandidate`; its fallback to a fresh run is in the start loop of `run.go` |
| Where is a transcript chosen? | `internal/transcript/transcript.go` `Registry.For` |
| Where is a dialog parsed/answered? | `internal/prompt/prompt.go`, `internal/orchestrator/dialog.go` |
| Where does a rule answer an approval? | `internal/prompt/request.go` (what is asked), `internal/orchestrator/dialog_confirm.go` + `internal/transcript/{pending,pending_tools,claude_tools}.go` (a wrapped command or OpenCode MCP tool named by the agent's log, a Claude MCP tool by the run's records, `internal/orchestrator/claude_tool_hook.go`), `internal/orchestrator/dialog_rules.go` (matching, answering) |
| Where is a rule made from a waiting dialog? | `web/src/components/{ApprovalBar,AllowRuleDialog}.tsx`, `web/src/lib/dialogRules.ts` |
| Where is reconciliation? | `internal/orchestrator/orchestrator.go` `StartReconcile`, `sweep.go` |
| Where are SSE types? | `internal/events/bus.go`; transport in `internal/api/stream.go` |
| Where are built-in skills? | `internal/orchestrator/builtin_skills.go` |
| Where does an issue follow its tasks? | `internal/orchestrator/issues.go` `followStatus`, `syncIssueStatus` |
| Where does the slash menu come from? | `internal/agentskills/agentskills.go` `Discover`, `internal/orchestrator/slash_skills.go` |
| Where is the artifact working folder? | `internal/artifacts/workspace.go`, `internal/orchestrator/artifact_refs.go` |
| Where is artifact history kept? | `internal/store/artifact_revision.go`, `UpdateArtifact` in `internal/store/artifact.go`; diff/restore in `internal/orchestrator/artifact_revisions.go` |
| Where is herdr launched/connected? | `internal/herdr/session.go`, `client.go`; which runtime, in `internal/runtimebackend/runtime.go` |
| Which herdr versions are accepted, and what does a wrong or missing one show? | `internal/herdr/version.go` (range, `ProtocolError`, `BinaryError`); `internal/orchestrator/runtime_problem.go` (`HerdrHealth.problem`), `checkRuntime` in `cmd/delta-agent/doctor_checks.go`, `web/src/components/HerdrProblem.tsx` |
| Where does the built-in host decide an agent's status? | `internal/termhost/status.go` `classify`, `internal/termhost/pane.go` `applyVerdictLocked` |
| Where is the UI route table? | `web/src/lib/router.tsx` `matchRoute`, `web/src/App.tsx` |
| Where are API types in the UI? | `web/src/lib/api.ts` |
| Where are mock fixtures? | `web/src/lib/mock.ts` (issues in `mockIssues.ts`, live settings in `mockSettings.ts`, insights in `mockInsights.ts`, pull requests in `mockPullRequests.ts`, connections and secrets in `mockConnections.ts`, their tools in `mockConnectionTools.ts`, the connection catalogue in `mockConnectorCatalog.ts`, Settings › Data's backups in `mockBackups.ts`) |
| Where is the list of standard connections? | `internal/connectors/catalog.go` (`[connections] catalog_file` adds user entries through `internal/connectors/custom.go` and `internal/orchestrator/connection_catalog.go`); the wizard is `web/src/components/ConnectionCatalog.tsx`, each service's icon `web/src/components/ServiceIcon.tsx` |
| Where is a bake-off listed, its progress shown, its "ready to compare" alert raised? | `internal/orchestrator/bake_off_ready.go`; UI `web/src/pages/BakeOffs.tsx`, `web/src/components/BakeOffRow.tsx` (also on the dashboard and Waiting on me), `RailBakeOffs` in `web/src/components/Rail.tsx`, `alertBakeOffReady` in `web/src/hooks/useTaskNotifications.ts` |
| Where is a bake-off created, compared, kept or closed? | `internal/orchestrator/bake_off.go`; store `internal/store/bake_off.go`; UI `web/src/pages/BakeOff.tsx` (compare + keep/close dialogs), the *Bake-off* option in `web/src/components/NewTaskDialog.tsx`, `web/src/lib/bakeOffs.ts` |
| Where are project insights computed? | `internal/store/insights.go` (`ProjectInsights`, `CrossProjectInsights`); `internal/orchestrator/insights.go`, `internal/api/insights.go`; UI `web/src/pages/Insights.tsx` and `AcrossProjects.tsx` |
| Where are spend limits enforced? | `internal/orchestrator/spend_limits.go` (budgets, task limit pause, alerts), checked from `checkProjectCost`, `applyUsageHolds` and `recordUsage`, and for Agent chat in `chat_spend.go`; sums in `internal/store/{spend,chat_spend}.go`; UI `web/src/components/PlatformSpendControls.tsx`, `SpendPausedNotice` in `web/src/pages/taskDetail/parts.tsx` |
| What do spend limits count? | API-key work only, Agent chats included: billing modes in `internal/orchestrator/billing.go`, per-run resolution in `runBillingSQL` (`internal/store/agent_billing.go`); UI `web/src/components/AgentBillingSettings.tsx` |
| Where does a task pick its account, platform and model? | `web/src/lib/agentAccounts.ts` (account list, visibility, model rules, layer inference), `web/src/components/{AgentAccountFields,AgentModelFields}.tsx`; a family's version at start in `internal/orchestrator/model_choice.go`; account default platforms in `internal/orchestrator/agent_accounts.go`, `internal/store/agent_account_defaults.go`, `web/src/components/AgentAccountDefaults.tsx` |
| Where does a pause hold work back? | `internal/orchestrator/pause.go` (`pausedFor`), checked in `queue.go` `admitQueued`, `run.go` `startTask`, `schedules.go` `runSchedule`, `triggers.go` `fireTrigger`, `subtasks.go` `captureSubtasks` |
| Which module owns a page, a context section or a guide? | `internal/modules/modules.go` (catalogue); server checks in `internal/orchestrator/modules.go` and its callers; UI `web/src/lib/modules.ts`, `NAV` in `web/src/components/Rail.tsx`, `ROUTE_MODULE` in `web/src/App.tsx` |
| Where are live settings applied? | `internal/orchestrator/settings.go` `changeSettings`; layer in `internal/config/overrides.go`; backend switch in `internal/orchestrator/runtime_switch.go` |
| Where is the release check, What's new and self-update? | `internal/updates` (manifest, semver, changelog section), root `changelog.go` (embedded `CHANGELOG.md`), `internal/orchestrator/updates.go`, `internal/store/release_state.go`, `internal/api/updates.go`, `cmd/delta-agent/update.go`, `web/src/components/UpdateSettings.tsx`, `web/src/lib/mockUpdates.ts`, `scripts/release.sh` (`latest.json`) |
| Where is a task's container launched, mounted and swept? | `internal/orchestrator/container.go` (`prepareRunScope`, `containerMounts`, `containerWrapperScript`, `ensureContainerImage`, `sweepContainers`), a check's in `checkcontainer.go`; engine options in `internal/container` |
| Where is the first-run setup? | `web/src/components/{SetupWizard,FirstTaskGuide}.tsx`, `web/src/lib/setup.ts`; its checks in `internal/orchestrator/setup.go` (`SetupStatus`, `recommendBackend`) over `internal/agentcheck`, the clone (shared with New project › Clone a repository) in `internal/orchestrator/project_clone.go` (jobs, a connection's git token) and `internal/worktree/clone.go` (git, progress, the host-bound credential helper), `web/src/components/CloneRepository.tsx`, the sample project in `internal/orchestrator/sample_project.go`, `internal/sampleproject` and `internal/worktree/init.go`, handlers in `internal/api/setup.go` |
| How is Delta Agent released and installed? | `scripts/release.sh` (`build`: the UI once, the binaries for linux and darwin on amd64 and arm64, `install.sh` filled in, the Homebrew formula, `SHA256SUMS`, notes from `CHANGELOG.md`; `publish`: cosign and the GitHub release; `tap`: the Homebrew tap; `changelog`: folds `changelog.d/` into `CHANGELOG.md`; `changes`: what upgrade notes cover), `scripts/install.sh` (the installer), `scripts/version.sh` (the semver of a build), `cmd/delta-agent/version.go`, `scripts/verify-publication.sh`, `.github/workflows/release.yml`, `CHANGELOG.md`; procedure in `docs/development.md`, "Releasing Delta Agent" |
| Which agent CLI versions are supported, and how is a new release tested? | `internal/agentcheck` `Ranges`; `internal/prompt/testdata/fixtures.json` + `compat_test.go` generate `docs/compatibility.md` (`make compat`); a run's version in `internal/orchestrator/agentversion.go`; the daily workflow `.github/workflows/agent-compat.yml` runs `scripts/agent-compat.sh`; UI `ApprovalBar.tsx` (unread dialog, Capture screen), `AgentPlatforms.tsx`, `RunPanel` in `pages/taskDetail/RailPanels.tsx` |
| Where is the demo? | `web/src/lib/demo.ts` (tour stops, state, enter/leave), `web/src/components/DemoBar.tsx`, the links in `AuthGate.tsx` and `SetupWizard.tsx`; it runs on the mock fixtures (`lib/mock.ts`, loaded by `lib/mockLoader.ts`); `npm run build:demo` builds it alone into `web/dist-demo` |
| Where do connections reach an agent? | `internal/orchestrator/connections.go` `prepareConnections`, called from the start loop in `run.go` |
| Where is a secret read or its consent decided? | `internal/orchestrator/secrets.go` `ReadTaskSecret`, `DecideSecretRequest`; sealing in `internal/secretbox` |

## Suggested reading paths

- **Lifecycle change**: `model.go` statuses → `lifecycle.go` → `run.go` →
  `tasks.go` → `api/server.go` tests.
- **New API feature**: `api/server.go` route → handler file → orchestrator
  method → store repository → `contracts/api.md` → `web/src/lib/api.ts`.
- **Transcript/agent change**: `herdr` call → `orchestrator/run.go` delivery →
  `transcript` adapter → `chat.go`/UI rendering.
- **UI work**: `App.tsx` → `lib/api.ts` → page → components → `styles/tokens.css`
  and the page stylesheet.
