# Development

## Prerequisites

- Go 1.27.4 (`go.mod`)
- Node 24+ / npm 11+
- Optional `herdr` 0.9.0+ on `PATH` (protocol 22 or later) for the herdr backend
- At least one of `claude`, `codex`, `opencode`, `agy` on `PATH`
- Optional: `sqlite3` for inspecting the database, `curl` for API checks

The server runs on Linux and macOS; on Windows, run it inside WSL 2 (see
[Windows: run inside WSL 2](user/getting-started/install.md#windows-run-inside-wsl-2)).
A native Windows build compiles (`make cross`) but `delta-agent serve` prints the
supported path and exits.

## First run

```bash
make build          # npm deps, Vite build, embed, Go binary
./bin/delta-agent doctor
./bin/delta-agent      # serve; http://127.0.0.1:8789
```

The first start creates:

- `~/.config/delta-agent/config.toml` (defaults, editable)
- `~/.local/share/delta-agent/delta-agent.db`
- the runtime: the built-in terminal host on Linux and macOS, elsewhere a headless herdr
  session named `delta-agent` when `auto_start = true`

`XDG_CONFIG_HOME` and `XDG_DATA_HOME` are honoured. `[server] db`,
`[git] worktree_root` and `[storage] backup_dir` expand a leading `~`.

A new config.toml names its backend (`config.FreshBackend`); one without
`[runtime]` means herdr. With herdr, attach to the real terminals at any time:

```bash
herdr session list
herdr session attach delta-agent
```

Switch with `[runtime] backend`, or live under Settings → Runtime while no
task is active. With `direct` the server starts the built-in terminal host on
demand (`<data dir>/host.sock`, log
in `<data dir>/host.log`), and the host keeps the agents across server
restarts:

```bash
./bin/delta-agent host status    # pid, protocol, agent count
./bin/delta-agent attach         # list workspaces; `attach <task id>` opens one here, Ctrl-] detaches
./bin/delta-agent host stop      # ends every agent in it
./bin/delta-agent host --socket /tmp/h.sock --log-level debug   # a host in the foreground
```

`delta-agent attach` reads the stored `runtime.backend` too, and `delta-agent doctor`
every stored setting, so a change under Settings applies to them without
editing config.toml.

After changing `internal/termhost` or `internal/vt`, stop the host so the next
server start runs the new binary: a running host keeps the code it started
with. The rail footer, Settings › Runtime, `delta-agent doctor` and `delta-agent host
status` say when the host runs another build than the server, and the server
replaces an older host on its own once it runs no workspace (a host that
reports no build has to be stopped by hand).

## Commands

### Build and verify

| Command | Effect |
| --- | --- |
| `make deps` | Install the locked web dependencies with `npm ci` |
| `make web` | Build the SPA, copy `web/dist` into `internal/api/dist` and add Go notices |
| `make build-go` | Backend only, fast loop (no UI rebuild) |
| `make build` | `make web` + stripped, static Go binary in `bin/delta-agent` |
| `make docs` | Check the user documentation: the pages in `docs/site.json` and every link, anchor and image in them (`internal/docscheck`; part of `make test`) |
| `make run` | `build-go`, then run `./bin/delta-agent serve` in the foreground |
| `make doctor` | `build-go`, then `./bin/delta-agent doctor` |
| `make test` | `scripts/test.sh`: every Go test, the orchestrator's dealt over 4 processes (`TEST_SHARDS`), because its tests cannot run in parallel within one; the 20 minute timeout is per process |
| `make race-changed` | `go test $(RACEFLAGS) -timeout 20m -p 1` on the packages `scripts/changed-packages.sh` lists |
| `make race` | `go test $(RACEFLAGS) -count=1 -timeout 20m -p 1 ./...` (tens of minutes) |
| `make vet` | `go vet -trimpath ./...`, with less memory for the compiler (`BUILD_GOGC`, 25; `make vet BUILD_GOGC=100` is Go's default). Run it before `make test`, which then reuses its builds |
| `make fmt` | `gofmt -w internal cmd` |
| `make verify` | `check-private`, `vet`, `test`, full `build` |
| `make verify-docs` | the checks for a change to documentation alone: `check-private`, `docs`, the Go tests that read a documentation file (`DOCS_TESTS` in the `Makefile`) and the glossary's |
| `make check-private` | `scripts/check-private.sh`: no private ticket id or name in the working tree, by the deny file of [Keep private text out](#keep-private-text-out); passes when there is none |
| `make cross` | `go build ./cmd/delta-agent` and `go vet ./...` for `GOOS=windows` and `darwin`, with `BUILD_GOGC` too (about 14 minutes on a cold cache; not part of `verify`) |
| `make smoke` | `build-go`, then `scripts/smoke.sh` (Claude by default) |
| `make config-docs` | regenerate `docs/configuration.md` from `internal/config`'s schema |
| `make release` | `scripts/release.sh build`: the release files in `release/` (binaries for Linux and macOS, `install.sh`, the Homebrew formula, `SHA256SUMS`); `RELEASE=v1.4.2` builds that tag ("Releasing Delta Agent") |
| `make clean` | remove `bin/`, `release/` and embedded UI assets |

GitHub Actions runs the checks: `make verify` (which also checks the
user documentation), the UI typecheck and tests, a formatting check, `make cross`
and a race-tested subset. The subset covers events, herdr and the terminal
host; use the wider race checks in AGENTS.md when a change calls for them.

`.github/workflows/ci.yml` runs them for pull requests, the merge queue and
`main` ([Branches and merging](#branches-and-merging)). It uses no secrets, so a
pull request from a fork can run it. `macos.yml` runs the tests on a Mac.
`.github/workflows/release.yml` publishes a
version tag ("Releasing Delta Agent").

A pull request or queue entry that changes only documentation runs `make
verify-docs` instead: `Verify` runs that, and the other required jobs pass
without doing anything. `scripts/docs-only.sh` decides, in each job: Markdown at
the top level and under `docs/` and `.github/`, `docs/site.json` and
`docs/user/assets/` are documentation; any other path, or a comparison that
fails, runs everything. So does every commit on `main`, which finds a test that
reads a documentation file and is missing from `DOCS_TESTS`.

Every action in a workflow is pinned to a commit, with its version in a comment.
To update one, take the new tag's commit (`git ls-remote --tags
https://github.com/<owner>/<action>.git`, the `^{}` line when there is one) and
change both. Check a workflow with [actionlint](https://github.com/rhysd/actionlint)
and [zizmor](https://docs.zizmor.sh).

The version is `scripts/version.sh`'s semver (`1.4.2` on a tag,
`1.4.3-dev.3+g1a2b3c4` between tags), injected with
`-ldflags -X main.version=…`. A `go build` or `go run` without it reports
the version Go stamps from the checkout, or `0.0.0-dev` (`cmd/delta-agent/version.go`).

An official release (a version tag, and on GitHub only in
`deltaagent-app/delta-agent`) also gets the public issue tracker that Report a
problem opens: `scripts/release.sh` injects
`internal/config.defaultIssueURL`, and `scripts/publish-image.sh` passes it to
the `Dockerfile` as `ISSUE_URL`. Any other build leaves it empty and offers the
report's text to copy. To try it:

```bash
go build -ldflags "-X deltaagent.app/delta-agent/internal/config.defaultIssueURL=https://github.com/deltaagent-app/delta-agent/issues" -o /tmp/delta-agent ./cmd/delta-agent
```

### Dependency advisories

`make audit` (`audit-go`, `audit-web`) looks for known vulnerabilities:
`govulncheck`, pinned in the Makefile, fails on any vulnerability whose code
Delta Agent calls; `npm audit` fails on a high or critical finding and only
shows lower ones. `.github/workflows/dependencies.yml` runs it on changes and
daily.

`overrides` in `web/package.json` moves linkedom, which only
`astryx experimental export` uses, to an htmlparser2 without the domutils
advisories. Remove it once linkedom asks for htmlparser2 11 or newer.

### Third-party notices

Settings → About opens `/THIRD-PARTY-NOTICES.txt` from the embedded UI.
Run `make build` after changing dependencies. The backend-only fast loop
reuses the previous embedded assets, including their notices.

- Vite writes `web/dist/THIRD-PARTY-NOTICES.txt` from the emitted chunks,
  fonts and runtime helpers. `web/scripts/notices.mjs` checks installed
  versions against the lockfile. The dev server previews the web runtime
  dependencies from the lockfile because it has no production bundle.
- `scripts/notices.sh` combines that file with the Go toolchain license and
  the target's `CGO_ENABLED=0 go list -deps ./cmd/delta-agent` module notices
  in `internal/api/dist`. The Makefile, Docker builder and release script
  run it before compiling. The release script repeats it per target, even
  with `SKIP_WEB=1`. Keep the web-only copy out of precompression so the
  browser always receives the combined text.

On upgrades, check for vendored code and notices outside package roots.
The reviewed copies in `web/scripts/notices/` cover the upstream
[Astryx](https://github.com/meta/astryx/blob/main/LICENSE) and
[StyleX](https://github.com/meta/stylex/blob/main/LICENSE) licenses omitted
from npm, Unicode data used by FormatJS, and software already bundled by
Mermaid. elkjs is EPL-2.0: its notice also says where the source code is. Check Mermaid's and its parser's `dist/chunks/*core/*.map`
sources against the corresponding npm tarballs before updating the version
guards. The path-browserify source identifies Node's POSIX path code but
doesn't give a package version. These checks cover what ships inside the
binary. Separately installed agent CLIs and container packages are outside
that scope.

### Run and manage the server

```bash
go run ./cmd/delta-agent serve --log-level debug
scripts/start.sh                     # detached; builds only if the binary is missing
scripts/start.sh --build             # full `make build`: SPA + embed + binary
scripts/start.sh --build-go          # backend only, fast loop (keeps the embedded UI)
scripts/start.sh --foreground        # stay in this terminal
scripts/restart.sh --build           # full build, then stop + start
scripts/restart.sh --build-go        # backend-only build, then stop + start
scripts/stop.sh                      # SIGTERM, wait for the drain, SIGKILL after 180 s
scripts/stop.sh --timeout 0          # SIGKILL at once (cuts off in-flight work)
scripts/server.sh status             # pid, url, log, health
scripts/server.sh logs -f            # follow the log
./bin/delta-agent service install       # or: a login service (systemd/launchd) runs it
```

- `--build` maps to `make build` and refreshes `internal/api/dist`, the embed
  and `bin/delta-agent`. `--build-go` maps to `make build-go` and leaves the
  embedded SPA alone; use it only when `web/` did not change.
- A build is skipped when `bin/delta-agent` exists and no flag is given, and a
  stale embedded SPA (older than `web/src`) is reported as a warning, also by
  `scripts/server.sh status`.

- Detached pid: `~/.local/share/delta-agent/delta-agent.pid`
- Log: `~/.local/share/delta-agent/server.log`
- `--config PATH`, `--addr ADDR`, and `-- <serve flags>` are forwarded.
- A hand-started server (no pidfile) is found through the `pid` its
  `/api/health` reports to same-host callers, checked against
  `/proc/<pid>/cmdline` on Linux or the command name and arguments from
  `ps` on macOS. On Linux the server is non-dumpable, so `ss -p` and
  `lsof` cannot name the owner of its port; they remain the fallback for a
  server built before the health field. `start` falls back to the pid it
  launched, and keeps a server that runs but does not answer within 15 s (a
  long migration) with its pidfile instead of orphaning it.
- `stop` (and the stop inside `restart`) waits up to 180 s for the server to
  exit before it sends SIGKILL. That is serve's own worst case,
  `orchestrator.ShutdownGrace` (2m30s), plus a margin: serve cancels the
  starts in flight when SIGTERM arrives (`Orchestrator.BeginShutdown`), then
  HTTP shutdown and `Orchestrator.Close` wait on that same work against one
  deadline, so git can finish a worktree create before SQLite closes. An idle server exits in
  well under a second; a stop past 5 s is real drain work and prints a
  progress line every 15 s. `--timeout SECONDS` (or `DELTA_AGENT_STOP_TIMEOUT`)
  changes the deadline and `--timeout 0` kills at once. Ctrl-C stops waiting
  and leaves the server draining, its pidfile kept so a later `stop` finds
  it. `TestServerScriptOutwaitsShutdown` fails when `STOP_TIMEOUT_DEFAULT` in
  `scripts/server.sh` drops below `ShutdownGrace`.
- The scripts are developer tools. When `delta-agent service install` made a
  login service that serves the same config file (`delta-agent service status
  --json --config <config>`), `start`, `stop` and `restart` go through it
  (`delta-agent service start|stop`) and `status` names it. `--foreground`,
  `--addr` and serve flags never do.
- A build flag means the build goes live. A service on another
  binary, such as another checkout's seen from a worktree, makes the
  command fail before it builds or stops anything, with the command that
  moves the service. Without a build flag it is only a warning.
- `status` flags a service on another binary than `$BIN`, and a server whose
  version lacks commits of this checkout. `doctor` and Settings › Health flag
  the same in the login service check.
- With a login service, the service's own stop applies. It waits 180 s too
  (`TimeoutStopSec`, `ExitTimeOut`: `serviceStopTimeout`); `--timeout` does
  not apply to it.
- Script overrides: `DELTA_AGENT_CONFIG`, `DELTA_AGENT_ADDR`, `DELTA_AGENT_BIN`,
  `DELTA_AGENT_DATA_DIR`, `DELTA_AGENT_LOG`, `DELTA_AGENT_PIDFILE`,
  `DELTA_AGENT_STOP_TIMEOUT`.

### Frontend

```bash
cd web && npm run dev        # Vite on :5173, proxies /api to :8789
cd web && npm run dev:mock   # fixtures + fake SSE, no backend
cd web && npm run typecheck  # tsc --noEmit
cd web && npm test           # node --test scripts/*.test.mjs (i18n locale and catalogue modules)
cd web && npm run i18n:check # message catalogues and glossary translations: syntax, arguments, unused keys
make messages                # copy the server's messages (internal/i18n) into en.json
cd web && npm run theme:build  # regenerate the Astryx signal-box theme
cd web && npm run theme:check  # fail if the generated theme drifted
cd web && npm run build      # typecheck + production build
cd web && npm run build:demo # the demo alone (VITE_MOCK=1 VITE_DEMO=1) into web/dist-demo
cd web && npm run preview
```

The dev server's pages need a sign-in too: put the `/#token=…` of
`delta-agent token url` after the address you browse to
(`http://localhost:5173/#token=pll_…`).

`?mock=1` in the URL forces mock mode against the same fixtures. They are
also the product's **demo** (`?demo=1`, which opens the guided tour;
`web/src/lib/demo.ts`), so they ship in every build as a chunk of their own
that only mock mode loads (`lib/mockLoader.ts`): keep them made up, with no
real names, accounts or paths (`/home/dev`, people like Sam Rivera). A stop of
the tour names a fixture by id; when a fixture it points at changes, walk the
tour (`?demo=1`, Next to the end) at 1440×900 and 390×844.
Five more switches change what the mock serves. Each sticks for the tab, and
the `=0` form turns it off:

- `?first-run=1` starts as a new install, with no project and no agent platform
  enabled. It opens the wizard.
  A project created there is kept until the page reloads. The reload
  brings first run back. The wizard's own place (step, the first task's
  guide) is in localStorage `platform.demo.setup` (mock mode keeps its own
  `platform.demo.*` keys apart from the real panel's): remove it to start
  over.
- `?auth=1` makes the server require a token, so the token gate shows;
  `/?auth=1#token=pll_demo` is a first sign-in, which hands the token over.
- `?runtime-down=1` makes the runtime unreachable: the dashboard's banner with
  its explanation and Details, and the rail footer's red lamp. `=missing` is a
  herdr that is not installed and `=old` one that is too old, on the
  dashboard, in Settings › Runtime and in the wizard; switching to the
  terminal host ends both.
- `?many-projects=1` serves thirty projects instead of three, to see what a
  long project list does to a page.
- `?threads=many` serves two hundred threads in Agent mode, among them every
  reason a thread can need its person for; `=one` serves a single thread that
  asks a question and `=none` serves none.

Frontend verification is typecheck, `npm test` (Node's own runner, for the
modules that load outside Vite), build (which runs the catalogue check), mock
mode and a headless browser check. There is no component test runner.

`localStorage.setItem("platform.locale", "en-XA")` and a reload show the
pseudo-locale: every extracted string bracketed and accented, so text that was
never extracted stands out. `"nl"` (any catalogue in `web/src/i18n/messages/`)
previews a translation; remove the key to follow the browser again. See
[guides/translations.md](guides/translations.md).

Astryx component styles are compiled from source by
`@astryxdesign/build/vite` (`web/vite.config.ts`), not loaded from the
package's prebuilt `astryx.css`. The build emits one shared
`astryx-stylex-*.css` beside the entry CSS; keep that import out of
`main.tsx` and keep the `product` layer last in `styles/layers.css`.

### Tests and live checks

`.github/workflows/macos.yml` runs vet, the Go and UI tests and a build with
the embedded SPA on a Mac. On that disposable machine
`DELTA_AGENT_TEST_KEYCHAIN=1` also tests account detection and credential reads
with a temporary Keychain and a fake token. `python3 scripts/smoke-attach.py`
then starts that binary in a temporary home, checks server and host status,
attaches through a real PTY, verifies the pane size and raw-mode restoration,
and stops both processes. Run it locally after `make build`.

```bash
make test                                         # all Go tests, cached per package
scripts/changed-packages.sh                       # Go packages this branch changed
make race-changed                                 # race detector on those packages
make race                                         # full clean race run (tens of minutes)
make cross                                        # Windows/macOS build + vet, tests included
go test ./internal/api -run TestAuth -v           # one package / pattern
go test ./internal/orchestrator -run TestStartTask
go test ./internal/store -run TestMigration
go test ./internal/herdr -run TestSubscriptionLoss

./bin/delta-agent doctor                             # config/socket/runtime/agent health
go run ./cmd/delta-agent doctor --e2e                # real agent: create, prompt, read, stop
./bin/delta-agent doctor --fix-usage --dry-run       # preview the usage recount and context count of ended runs
./bin/delta-agent secrets scrub --dry-run            # count stored rows still holding a secret value or credential
./bin/delta-agent secrets status                     # none, plain, locked or open; protected or not
scripts/smoke.sh claude                           # full task lifecycle, isolated free port (PORT= to pin)
scripts/smoke.sh codex
scripts/smoke.sh opencode
scripts/smoke.sh agy
scripts/smoke.sh claude imports                   # Claude's external-imports question
SMOKE_BACKEND=direct scripts/smoke.sh claude      # the same on the built-in terminal host
SMOKE_MODEL=opencode-go/deepseek-v4.1-flash scripts/smoke.sh opencode  # pin the agent's model
SMOKE_CODEX_APP_SERVER=1 SMOKE_RESUME=1 scripts/smoke.sh codex  # Codex over structured messages, with a server restart under the live agent
SMOKE_CLAUDE_STREAM_JSON=1 scripts/smoke.sh claude  # Claude Code: first the terminal app (folder trust), then resumed over structured messages, with a server restart
scripts/smoke.sh claude confined                  # Sandboxed: workspace write only, no network
SMOKE_CONTAINER_HOME=~/agent-home scripts/smoke.sh codex confined  # the same in a container; agent signed in there
SMOKE_CONTAINER_HOME=~/agent-home SMOKE_CONTAINER_RUNTIME=podman SMOKE_RESUME=1 scripts/smoke.sh claude  # + stop, container removed, retry resumes, follow-up reply
scripts/stub-model-api.py 172.31.0.1 18960 /tmp/stub.jsonl  # a stand-in Messages API for that run with no sign-in (docs/notes/container-engines.md)
DELTA_AGENT_CONTAINER_GATEWAY=relay ./bin/delta-agent doctor  # a Docker Desktop/Podman machine run gateway (relay container + volume) on a Linux engine
CONTAINER_LIVE=docker go test -run TestLiveRunnerContainer ./internal/runner  # a runner's container gateway on both transports, refusals on its event stream (built-in image built first)
CONTAINER_LIVE=docker CONTAINER_LIVE_IMAGE=<image with git, curl, socat> go test -v -run TestLiveSandboxRecipe ./internal/orchestrator  # one table of expectations for the project sandbox, in bubblewrap (skipped where it does not work) and in a container (only with CONTAINER_LIVE)
CONTAINER_LIVE=docker CONTAINER_LIVE_IMAGE=<image with git, curl, socat> go test -v -run TestLiveSandboxConnections ./internal/orchestrator  # a sandboxed task calls a local MCP server; its token is searched for in the sandbox
CONNECTION_LIVE_CLIS=<paths of agent CLIs, comma separated> go test -v -run TestLiveConnectionCLIs ./internal/orchestrator  # each real CLI calls a tool from bubblewrap against a local stand-in model; no sign-in, no inference
SANDBOX_LIVE_CLIS=1 go test -count=1 -v -run TestLiveSandboxEscapes ./cmd/delta-agent  # each installed agent CLI in every mode tries to leave the sandbox, in a real server against a stand-in model API; CONTAINER_LIVE and CONTAINER_LIVE_IMAGE add containers (docs/notes/sandbox-clis.md)
SANDBOX_LIVE_CLIS=1 go test -count=1 -v -run TestLiveSandboxMove ./cmd/delta-agent  # a filled project to the sandbox and back to the host, in a real server against the stand-in model; SANDBOX_LIVE_OLD=<older binary> makes the database with that version first, SANDBOX_LIVE_ENGINES=docker takes containers
SANDBOX_LIVE_CLIS=1 go test -count=1 -v -run TestLiveSandboxOrHost ./cmd/delta-agent  # one project per choice, each installed agent CLI starts in both, before and after the two change places; CONTAINER_LIVE and CONTAINER_LIVE_IMAGE add containers
SANDBOX_LIVE_CLIS=1 go test -v -run TestLiveSandboxCLIs ./internal/orchestrator  # the installed agent CLIs start in that bubblewrap sandbox (--version only, no sign-in)
SMOKE_PERMISSION=read_only scripts/smoke.sh codex basic             # any case in another permission mode
DELTA_AGENT_TEST_CHAT_CLI=1 go test -count=1 -v ./internal/orchestrator -run '^TestThread(Codex|OpenCode|Antigravity)Probe'  # may another agent CLI write Agent replies (docs/runtime-model.md, Other agent CLIs); no inference, =live adds one Codex turn
go test ./internal/termhost ./internal/vt         # host and emulator, with a fake agent
make compat                                       # regenerate docs/compatibility.md and the README's table from internal/prompt/testdata/fixtures.json
make compat-latest                                # the same, after looking up each CLI's latest release for the README (testdata/latest.json)
make config-docs                                  # regenerate docs/configuration.md from internal/config's schema
make agent-compat                                 # the scheduled compatibility job with the CLIs on PATH (AGENT_COMPAT_INSTALL=0 keeps them)
AGENT_USER_LIVE=agent …  # the agent user rewriting a repository, and putting links in it, while the server and a runner use Git there; needs a second account, so a container: see TestLiveAgentUserGit in internal/orchestrator
GIT_CONTAINER_LIVE="podman debian:stable-slim" go test -run TestLinksLeadNoWriteOutside ./internal/gitguard  # links that a real container puts in a Git folder; the image has to be there
AGENTCHECK_LIVE=1 go test -v -run TestLiveAgentCLIs ./internal/agentcheck  # each installed CLI's version and sign-in, as setup and doctor ask
TERMHOST_LIVE=codex go test -v -run TestLiveCodexLaunch ./internal/termhost  # the installed Codex in the host, untrusted folder: no idle before the trust question
```

Keep `TMPDIR` short (the default `/tmp` is fine): some tests make Unix sockets
under it, and Linux refuses a socket path over 107 bytes.

The race detector is the slowest check by far: the full `make race` has taken
15 to 65 minutes, half an hour on average, while other tasks share the
machine, against a few minutes for `make test`. "Verify before handing back"
in AGENTS.md says when it is needed; most concurrency changes need only
`make race-changed`.

`scripts/changed-packages.sh` compares the working tree, untracked files
included, with the later of the merge bases of `HEAD` with `main` and with
`origin/main`, so a branch that merged a newer `origin/main` than the local
`main` does not count what that merge brought in (`BASE=<ref>` picks another
base). A changed file belongs to the
nearest directory above it that holds Go files, so testdata, embedded files and
migrations count for their package. A change to `go.mod` or `go.sum` prints
`./...`; a branch that changed no Go package prints nothing, and
`make race-changed` then runs nothing.

Both race targets allow 20 minutes per test package and run package test
binaries one at a time. Race-instrumented SQLite setup is CPU-heavy; serial
packages keep one suite from starving another's deadlines. The timeout is per
package, not a limit on the whole invocation. `make race` also disables cached
results; `make race-changed` keeps them, so a rerun after a fix skips the
packages that already passed and have not changed since.

`RACEFLAGS` is `-race -trimpath -gcflags='modernc.org/...=-d=checkptr=0'`.
`-race` also turns on `-d=checkptr`, which checks every unsafe pointer
conversion. `modernc.org/sqlite` is C transpiled to Go and converts pointers
constantly, so under checkptr SQL parsing dominated every store-backed race
test: `internal/orchestrator` took about 18 minutes against its 20-minute
timeout. The flag drops checkptr for `modernc.org` only. Race
detection is unchanged everywhere and our own packages keep checkptr. To rerun
one race test by hand at the same speed, pass the same flag:
`go test -race -gcflags='modernc.org/...=-d=checkptr=0' -run '^TestName$' ./internal/<pkg>`.

The test targets build with `-trimpath`, which keeps the checkout's directory
out of Go's cache keys. Every task works in its own worktree, and without it
a fresh worktree recompiles every package and reruns every test. With it, a
package that is identical to one another worktree already tested reuses that
build. It reuses the test result too, unless its tests read a file from the
checkout (Go compares a read file's size and modification time, and every
checkout has its own) or an environment variable that differs per task
(`PATH` carries the task's id, and every test that starts `git` or another
binary reads it). `store` and `secretbox` are reused that way; `worktree`
and `transcript` run again.

A test above `internal/store` that needs a database uses
`internal/store/storetest`: `storetest.Open(t)` (or `WriteTemplate(t, path)`
for a test that opens the store itself) copies the bytes of one template
migrated once instead of replaying every migration, which costs seconds per
test under `-race`. The template is cached under
`~/.cache/delta-agent/storetest/` across packages and runs, keyed by the
migrations and the driver version; set `DELTA_AGENT_STORETEST_CACHE=off` to
build it in every binary, or to a directory to move it.

`doctor --e2e` and `smoke.sh` need a signed-in agent and a live herdr, or the
direct backend. See the [Codex direct-host runbook](notes/codex-direct-host-verification.md)
for the live smoke results and how to repeat them. The smoke script starts its own instance, its own herdr
session (or, with `SMOKE_BACKEND=direct`, its own terminal host on a socket in
its temporary folder) and a temporary repository, and cleans up on exit. It answers every dialog through the API with
its affirmative option and passes only when the task settles in `review` with a
reply from the agent that says what the brief asked for (`OK`). Delta Agent's own
status lines never count, so a run whose brief never reached the agent fails.
The `imports` case (Claude only) runs in a nested repository whose parent
`CLAUDE.md` imports a file outside the working directory. It also requires a
`dialog.unreported` and a "Yes" `dialog.answer` for Claude's "Allow external
CLAUDE.md file imports?" question on the timeline, and a reply with the codeword
that only the imported file holds.

A failed run keeps its evidence before cleanup removes it. The debug-level
`server.log`, herdr's `herdr-server.log` for the session (or the host's
`host.log`), `answers.log`, the
task, its conversation, its last screen and a full export are copied to
`$SMOKE_KEEP_DIR`, by default
`~/.local/state/delta-agent/smoke/<time>-<agent>-<case>-<pid>/`, and the script
prints the path. `answers.log` records every answer attempt: the dialog as the
task view showed it (options and cursor), the request, the response with its
error body, and the agent's screen after a refusal.

#### Desktop popups of a server you try out

A server started inside a Delta Agent task, with a data directory of its own,
raises no desktop popups: its test tasks would alert whoever uses the machine.
It logs `no desktop notifications` at start. To try the popups themselves, start
it with `env -u DELTA_AGENT_TASK_ID`.

#### A remote runner on one machine

A runner needs only its own data directory, so a second "machine" can be a
second process here. With a dev server running (`--config` pointing at a
throwaway data dir is safest), add a runner under Settings → Remote runners
(or `POST /api/runners`), then:

```bash
DELTA_AGENT_RUNNER_TOKEN=plr_… ./bin/delta-agent runner \
  --server http://127.0.0.1:8789 --name local-box \
  --data-dir /tmp/runner-a --log-level debug
```

It starts its own built-in host on `/tmp/runner-a/host.sock` and its
worktrees go under `/tmp/runner-a/worktrees`. Create a task with
`"runner_id": "rnr_…"` and a `repo_path` that exists for the runner. When
done, stop the runner (Ctrl-C) and then its host, which ends its agents:
`./bin/delta-agent host stop --socket /tmp/runner-a/host.sock`.

## Configuration

Config path: `~/.config/delta-agent/config.toml`. Missing keys get defaults;
unknown keys are ignored by the TOML decoder. `internal/config.finalize`
validates and normalises.

Common knobs:

```toml
[server]
addr = "127.0.0.1:8789"
auth = "on"                # "off": no sign-in, for a throwaway instance on loopback
allowed_origins = []
allowed_hosts = []

[herdr]
session = "delta-agent"
auto_start = true
protocol = 22

[agents]
default = "claude"
allowed = ["claude", "codex", "opencode"]
learnings = true
subtasks = true

[queue]
max_concurrent = 4
max_per_repo = 2
hold_above_memory_pressure = 0  # hold queued starts on a machine (server or
                           # runner) while its /proc/pressure/memory some avg10
                           # is above this %

[task_scope]
enabled = true             # each run gets its own transient systemd scope
memory_high = "4G"         # throttle and reclaim; lifted for the rest of a run
                           # that is stuck there for a minute
memory_max = "6G"          # hard line; an OOM kill happens inside this task
                           # and takes only the killed process
memory_swap_max = "1G"     # keep a task from pushing swap over the edge
oom_score_adjust = 500     # descendants outrank the agent (0) and a renderer (300);
                           # the agent's own server (opencode serve) stays at 0
slice = "deltaagent-tasks.slice"  # parent slice of every task scope
slice_memory_high = ""     # memory_high of the slice, for all tasks together:
                           # "16G" or "50%"; lifted until the next start when
                           # it holds them for a minute; empty = no limit

[git]
worktrees = true           # new tasks in a git checkout get their own worktree
worktree_root = ""         # default <data dir>/worktrees

[storage]
data_dir = ""              # default $XDG_DATA_HOME/delta-agent (the <data dir>)
retention_days = 0         # 0 = keep forever
trim_tool_output_days = 0  # 0 = keep all tool output
backup_dir = ""            # default <data dir>/backups
backup_time = "03:00"      # local HH:MM of the daily backup; "" = no scheduled backups
daily_backups = 7          # scheduled daily copies kept; 0 = none
weekly_backups = 4         # scheduled weekly copies kept; 0 = none
migration_backups = 1      # copies taken before an upgrade migrates the db; 0 = none
manual_backups = 5         # manual backups kept (Back up now, delta-agent backup); 0 = all

[logs]
format = "text"            # text|json

[notifications]
webhook_url = ""           # the destination named "default"
webhook_events = ["needs_input", "review", "done", "failed"]
webhook_format = "slack"   # slack|generic

# [[notifications.webhooks]]   # more destinations, each with its own events
# name = "ops"
# url = "https://example.com/hooks/platform"
# format = "generic"
# events = ["needs_input", "failed"]
```

The full surface, including `[[agents.custom]]`, is in the
[configuration reference](configuration.md) and
`internal/config/config.go`. Generated settings metadata is in
`internal/config/schema_fields.go`; run `make config-docs` after changing it.

## Common change recipes

### Add an HTTP endpoint

1. Add the route in `internal/api/server.go` `routes()`.
2. Add a handler in the matching `internal/api/*.go` file (or a new file for a
   new area). Decode, validate, call one orchestrator method.
3. Map new sentinel errors in `writeError` if needed.
4. Add or extend an orchestrator method; keep DB access in `internal/store`.
5. Classify the route: add its role in `internal/api/roles.go` (an admin
   mutation also needs a human gate in `internal/api/caller.go`), its project
   scope in `internal/api/membership.go`, and its Agent-mode Work feature group
   (`groupAgentTool`, `groupAlwaysCard` or `groupNoTool`) in
   `internal/api/work_features.go`.
6. Extend `docs/contracts/api.md`, `web/src/lib/api.ts` and
   `web/src/lib/mock.ts`.
7. Update the checked-in OpenAPI 3.1 contract `internal/api/openapi.json`
   (see `docs/contracts/api.md#versioning-and-compatibility`).
   `TestOpenAPIEveryRouteDocumented` and
   `TestOpenAPISpecIsStructurallyValid` in `internal/api/openapi_test.go`
   fail until the route is documented and its role, human gate and security
   match; run `go test ./internal/api`.
8. Add a test in `internal/api` (reuse `fake_herdr_test.go`).

### Add a database column or table

1. Add `internal/store/migrations/00NN_name.sql` (additive, numbered, with a
   header comment explaining the upgrade).
2. Extend the model type and the store repository methods.
3. Update the export/backup path if the table should be exported.
4. `go test ./internal/store` includes migration and reopen tests; add one.
5. Update `docs/contracts/api.md` if it appears on the wire.

Never edit a migration that has shipped. The first start of a build with the
new migration copies an existing database into the backup directory before
migrating it (`delta-agent-<time>-migrate-v<from>-to-v<to>.db.zst`), and an older
build refuses that database afterwards (`store.SchemaTooNewError`): to go back
to a branch without the migration, `./bin/delta-agent restore` that copy with
the server stopped. `./bin/delta-agent backup` still works for a copy at any
time.

### Add a UI page

1. Add `web/src/pages/YourPage.tsx` and a case in `web/src/App.tsx`. Declare
   the page with `lazy(() => import(...))` so its code loads on navigation.
2. Add a `matchRoute` branch in `web/src/lib/router.tsx` and a nav entry in
   `web/src/components/Rail.tsx`.
3. Add API functions/types to `web/src/lib/api.ts` and fixtures to
   `web/src/lib/mock.ts`.
4. Use existing hooks (`useApi`, `useEventStream`), Astryx components
   (`npx astryx component <Name> --dense` prints a component's props) and CSS
   tokens; do not add another component library or a CDN font.
5. Put its text in `web/src/i18n/messages/en.json` and render it with `t()` /
   `tRich()`, and its dates, numbers and costs through `lib/format.ts`
   ([guides/translations.md](guides/translations.md)).
6. Check 1440×900 and 390×844, keyboard focus, `npm run typecheck` and
   `npm run i18n:check`.

### Add text the server words for a person

1. Define it where it is used: `var msgX = i18n.Define("server.<area>.<name>",
   "English with {value}.", "where it shows; what {value} is")`. The English
   is ICU MessageFormat (`plural` and `select` for variants; no tags).
2. Send both: `out.Note, out.NoteMsg = msgX.Say(i18n.Args{"value": v})`, with
   a `NoteMsg *i18n.Msg` field (JSON `note_msg`, omitempty) beside it, the
   type in `web/src/lib/api.ts` and a mock fixture carrying it.
3. Show it with `serverText(item.note_msg, item.note)` from `web/src/i18n`.
4. Run `make messages` (copies it into en.json), then
   `go test -run TestServerMessages ./cmd/delta-agent` and `npm run i18n:check`.

### Extract a page's strings

Follow "Extracting a page" in [guides/translations.md](guides/translations.md):
move every string the page renders into `en.json` (sorted keys, a
`description` where a translator needs context), call `t()`/`tRich()`, pass
values through `lib/format.ts`, then check it in the pseudo-locale at both
sizes. `pages/AcrossProjects.tsx` is the worked example.

### Change a built-in skill

1. Edit the text in `internal/orchestrator/builtin_skills.go`.
2. Bump `builtinSkillVersion` so untouched copies refresh on boot.
3. Keep archives/edits intact (seeding must not overwrite them).
4. Update the relevant test and, if behaviour changed, the user docs in
   `docs/user/` and `AGENTS.md`.

### Add or change an agent kind

Check, in order:

1. `internal/config` (`BuiltinAgentKinds`, allowed list) and
   `internal/agentcheck` (version range, `CheckSignIn`, install, update and
   login command).
2. `internal/orchestrator`: `capabilities.go` (label, resume args,
   capabilities and `AgentPlatforms`), `agentmodel.go` (model/effort
   discovery, validation and defaults), `permissions.go` (mode mapping and
   its config default), `agent_providers.go` (`planName`), `billing.go`
   (plan row), `agent_logins.go` (sign-in runtimes and any host probe),
   `connections.go` (which connections load) and `platform_core.go` (how the
   core reaches the agent).
3. `internal/transcript` for its native log adapter (conversation messages,
   usage, context figures, recovery; `agy.go` is the Antigravity CLI
   example), and `internal/limits` for a plan usage reader.
   `internal/termhost/status.go` adds its screen rules, and `internal/prompt`
   its dialogs and fixtures in `internal/prompt/testdata/fixtures.json`.
4. Where the kind needs them: `internal/agentskills` (skill folders),
   `internal/egress` (`agentHosts`), `internal/container` (`SignedIn`,
   `LoginCommand`, `agent.Dockerfile`, project-image binaries) and the
   `web` agent labels (`agentLabel` in `web/src/lib/format.ts`).
5. Tests and docs: `permissions_test.go`, capability, agentmodel and
   agentcheck tests, `make compat` for `docs/compatibility.md`, the user docs
   in `docs/user/`, contracts and the glossary.

Custom kinds are config-only and have no conversation transcript.

### Support a new agent CLI release

Delta Agent reads the CLIs' screens and private files, so the versions it was
tested with are explicit: `agentcheck.Ranges` holds each CLI's
oldest supported release and newest tested major.minor, and
`docs/compatibility.md` lists them with every recorded screen. Doctor,
Settings › Subscriptions and each run's status line warn outside the range.
To take a new release in:

1. Run tasks on it and capture the screens Delta Agent depends on (a dialog of
   each kind, a question, a plan, idle and working): **Capture screen** on a
   task with an unread dialog, `herdr agent read <pane> --source visible
   --format ansi`, or `agent.read` on the built-in host. Use a disposable
   project with made-up data. Inspect the raw bytes and the visible text for
   prompts, names, account details, paths and secrets before saving each as
   `internal/prompt/testdata/<agent>_<what>.ansi`.
2. Add each file to `internal/prompt/testdata/fixtures.json` (agent, version,
   what it shows) and a test that parses it, in `internal/prompt` or
   `internal/termhost`.
3. Raise `Verified` (or `Min`) in `internal/agentcheck` and fix what the new
   screens broke. `TestCompatibilityMatrix` refuses a fixture newer than
   `Verified`, a `Verified` no fixture backs, a banner that disagrees with the
   manifest and a fixture no test names.
4. Run `make compat-latest` and commit `testdata/latest.json` and the
   regenerated `docs/compatibility.md` and `README.md` (its table of agent
   platforms). It looks up each CLI's latest release; `make compat` renders
   without looking. Run it before a Delta Agent release too: the README's
   "Latest release" column is as old as the date under the table.

A changed session log, MCP hook record or usage endpoint is the `formats`
list of the same manifest; its tests live in `internal/transcript` and
`internal/limits`.

### Add a model version

Only Claude's versions are listed by hand, because Claude Code has no command
that lists its models: add one line to `claudeModels` in
`internal/modelcatalog/catalog.go`, in the order the menu shows
(`Claude("opus", "5.6")` is `claude-opus-5-6`). That is the only edit on the
server. The menus, the subtask list and every family choice follow it, for
Claude Code and for Antigravity CLI, which lists some Claude models itself.
Take the id from the installed CLI or Anthropic's model list, never from
memory, and check that `make pricing` knows its price.

The other lists come from the CLIs and need no edit:

| Platform | Version is known when |
| --- | --- |
| Codex, and OpenAI's models in OpenCode and OpenCode Go | the id reads `gpt-<version>-<line>` and the line is in `openAILines` (a new line is added there) |
| OpenCode Go and other providers in OpenCode, Claude Code and Codex | the provider's own `family`, the id and the name agree, and the model is active |
| Antigravity CLI | Claude ids only; its Gemini names carry no usable version order |

Any other model, such as a preview, a dated id or a `-fast` variant, has no
family and is offered by its exact id only. Never widen a rule to guess one. A
family whose key hides a brand's spelling (`glm`) goes in `brandWords` in
`choice.go` and in `web/src/lib/modelChoice.ts`, with a line in
`testdata/labels.json`.

### Refresh or fix model prices

`make pricing` rewrites `internal/pricing/models.json`, the models.dev
snapshot built into the binary (one model per line, so the diff shows each
changed price). A running server also fetches the catalog daily into
`<data dir>/pricing.json`, laid over the snapshot. A new agent kind that
reports tokens but no cost prices them in its transcript adapter: split its
counters into `pricing.Tokens` (input without cache, output without
reasoning), look the model up in the registry's `pricing.Catalog`, and price
each call with its prompt size so tiers apply (see `codex_usage.go`, or
`claude_usage.go` for an agent that reports its own cost only at exit).

### Add an agent-output protocol block

1. Create/extend a small parser package (model it on `internal/learnings`).
2. Parse forgivingly, cap sizes, return the visible text without the block.
3. Wire capture into the run completion path in `internal/orchestrator`.
4. Add a built-in skill or platform guide so agents know the format.
5. Add fixtures and tests for malformed blocks.

## Branches and merging

`main` is the only long-lived branch, and every commit on it is one finished
change. Nobody pushes to it, admins included:

1. Branch from `main`, in this repository or in a fork. Keep the branch short
   and to one subject.
2. Open a pull request. Its title becomes the commit's title on `main` and its
   description the commit's message, so write them for someone reading the
   history. A draft runs the checks too.
3. The checks must pass and every review comment must be resolved. A
   maintainer approves each run of someone from outside.
4. A maintainer adds it to the merge queue (**Merge when ready**, or `gh pr
   merge <number>`). The queue tests the change on top of those ahead of it,
   squashes it into one commit and deletes the branch. A change that fails
   there leaves the queue; its pull request stays open.

A change that users notice adds a file of its own in `changelog.d/`
([its README](../changelog.d/README.md)), never a line in `CHANGELOG.md`: every
branch would add it at the same place and conflict with the others.

There is no need to update a branch that is merely behind `main`: the queue
does that test. Update it when it conflicts.

GitHub enforces this with three rulesets (Settings › Rules):

| Ruleset | What it does |
| --- | --- |
| Protect main | a pull request, the queue, squash only, resolved comments, and the CI jobs `Verify`, `Race subset`, `Build for windows` and `Build for darwin`; no force push, no deletion, no exceptions |
| Create version tags | only an admin creates a `v*` tag |
| Keep version tags | nobody moves or deletes one, admins included (a ruleset of its own, because an exception covers a whole ruleset) |

- Renaming a job in `ci.yml` means renaming it in the ruleset, or every pull
  request waits for a check that never comes.
- The tests on a Mac (`macos.yml`) are not required, because GitHub's Macs can be
  scarce. They run for `main` after a merge that changes more than documentation
  (`paths-ignore`, the list of `scripts/docs-only.sh`), and for a pull request
  that changes code close to the system. A failure on `main` is the next thing to
  fix: the release workflow runs them too and publishes nothing without them.
  A job that GitHub cancels for lack of a Mac needs only a rerun (`gh run rerun
  <id> --failed`). For any other branch: `gh workflow run macos.yml --ref
  <branch>`.
- The dependency audit is not required: a new advisory would stop unrelated
  work. Look at it before you merge.
- No approval is required while there is one maintainer, because GitHub lets
  nobody approve their own pull request. Someone from outside cannot merge
  anyway. With a second maintainer, require one approval and add a
  `CODEOWNERS` file.
- A fix for an older version goes to `main` first. Then branch `release/1.4`
  from the last `v1.4` tag, cherry-pick the fix there and tag it. The release
  workflow refuses a tag that is not on `main`, so extend that check the first
  time.

### Keep private text out

A pushed branch is public at once, and so are its commits' authors. A
maintainer whose work also has a private side (a tracker's ticket ids, a
customer's name) sets up the clone once:

```bash
git config user.email "<id>+<login>@users.noreply.github.com"
git config core.hooksPath scripts/hooks
```

Then write `.git/info/publish-deny` (in a linked worktree, the main
checkout's): one case-insensitive extended regular expression per line, such
as `(^|[^A-Za-z0-9])ABC-[0-9]+`; blank lines and lines starting with `#` are
skipped. The file is never committed. `scripts/hooks/pre-push` refuses a push
whose new commits match it (author, message, path, added line), and `make
check-private`, part of `make verify`, matches the working tree. Both name the
place, never the text, and pass without the file. Neither recognises an
arbitrary secret or reads pixels, and a pull request's own text is not
checked: read it before you post it. Write what a ticket was about, not its
id; where an example needs one, use `ABC-12`.

## Releasing Delta Agent

Releases come from GitHub Actions only, for a tag on a commit of `main`.

A release is a version tag, `vX.Y.Z` (or a pre-release, `vX.Y.Z-rc.1`).
Pushing it runs `.github/workflows/release.yml`, which publishes the release
files and the container image (next section). `scripts/release.sh` does the work
in both the workflow and a local try-out, so the build can be repeated by hand.

`scripts/verify-publication.sh` checks the destination before anything is
built, signed or pushed. It refuses a version tag until the HTTPS go-import
metadata of `deltaagent.app/delta-agent` names the repository whose workflow
runs, that repository can be read without signing in, and the version is not
published yet. Never point the metadata at the private repository to get past
that. A branch image skips these checks.

**Version numbers.** Semantic versioning, without the `v` everywhere but
the tag. Until 1.0.0 a minor release may break the API, the configuration or
the agent protocols; a patch release only fixes, and never adds a migration,
so moving between the patch releases of one line is safe both ways.
`delta-agent version` prints the release's version; a build between releases
prints the next patch's pre-release with the commit, `1.4.3-dev.3+g1a2b3c4`
(`scripts/version.sh`, which `make build` and the image use too).

**To release:**

1. On an up-to-date main, run `make verify` and `cd web && npm run typecheck`.
2. Write the release's section in `CHANGELOG.md`: `scripts/release.sh
   changelog v1.4.2` makes it from the files in `changelog.d/` and deletes them
   (without a version it only prints it). When `CHANGELOG.md` already has a
   section for the version, it refuses: add the printed entries by hand and
   delete the files. Edit the section where it needs it, and complete its
   **Upgrade notes**. `scripts/release.sh changes` lists what they must
   cover: the migrations added since the last tag (and the schema versions
   they move between), changes under `internal/config`, changes to
   `docs/contracts/api.md`, and the merged pull requests (the commits on main
   since that tag, one for each). Commit it.
3. Optionally try the build: `make release RELEASE=v1.4.2` after tagging
   locally, or `make release` before (a try-out named by
   `scripts/version.sh`). It writes `release/`; `sh release/install.sh --from
   release --dir /tmp/try` installs from it.
4. Merge it through a pull request, wait for the checks on `main`, and tag that
   commit: `git tag -a v1.4.2 -m "Delta Agent 1.4.2" && git push origin v1.4.2`.

The workflow then runs:

| Job | What it does | May write |
| --- | --- | --- |
| `build` | refuses a tag that is not on `main` or may not be published; `scripts/release.sh build`: refuses a tag that is not the commit, a tree with changes, a version without a `CHANGELOG.md` section, or an entry left in `changelog.d/`; builds the UI once; cross-compiles the static binary (`CGO_ENABLED=0`, `-trimpath`, `-X main.version=1.4.2`, plus the releases' address `-X deltaagent.app/delta-agent/internal/updates.defaultReleasesURL=…` when `RELEASE_URL` is set) for linux/amd64, linux/arm64, darwin/amd64 and darwin/arm64; writes `release/` and, for the highest stable release, `latest.json` | nothing |
| `macos` | the tests on a Mac (`macos.yml`); `publish` waits for them and for `build` | nothing |
| `publish` | attests the files' build provenance; `scripts/release.sh publish`: signs `SHA256SUMS` with cosign (keyless, as the workflow) and verifies the signature as install.sh will, then creates the GitHub release as a draft with every file attached, the `CHANGELOG.md` section and an install block as its notes, and publishes the draft | releases, attestations |
| `tap` | `scripts/release.sh tap`: commits the formula to the Homebrew tap, for the highest stable release | the tap, with its own token |
| `image` | the container image, as below | packages |

A release holds:

| File | What it is |
| --- | --- |
| `delta-agent_1.4.2_<os>_<arch>.tar.gz` | a folder with the `delta-agent` binary, `README.md`, `CHANGELOG.md`, `LICENSE` and `THIRD-PARTY-NOTICES.txt`. The archive carries the commit's time and no owner, so rebuilding the commit with the same Go gives the same bytes |
| `install.sh` | `scripts/install.sh` with the releases' address and signing identity filled in |
| `delta-agent.rb` | the Homebrew formula for this version |
| `SHA256SUMS` | the SHA-256 of each file above |
| `SHA256SUMS.sigstore.json` | the Sigstore bundle signing `SHA256SUMS`: its certificate names the workflow and the tag (`https://github.com/deltaagent-app/delta-agent/.github/workflows/release.yml@refs/tags/v1.4.2`, issuer `https://token.actions.githubusercontent.com`) |
| `latest.json` | the release-check manifest, on the highest stable release only (`version`, `released_at`, `release_url`, `install_url`); not listed in `SHA256SUMS` |

Each file is at
`https://github.com/deltaagent-app/delta-agent/releases/download/v1.4.2/<file>`.
GitHub serves the files of the release marked as the latest at
`…/releases/latest/download/<file>`, and `publish` gives that mark to the
highest stable release only. So the README's install command,
`install.sh` without `--version`, the opt-in release check and
`delta-agent update` all follow that one release. They read its `latest.json`
and make no GitHub API call. Do not move the mark by hand to a release without
a `latest.json`.

**Pre-releases.** A tag such as `v0.1.0-rc.1` publishes signed files and an
image tag like any release, marked as a pre-release. It writes no `latest.json`
and moves neither the latest release, the image's `latest` tag nor the tap.
Name it to install it, with its own copy of the installer:

```bash
curl -fsSL https://github.com/deltaagent-app/delta-agent/releases/download/v0.1.0-rc.1/install.sh |
  sh -s -- --version 0.1.0-rc.1
delta-agent update --version 0.1.0-rc.2     # from one candidate to the next
```

A pre-release needs a `CHANGELOG.md` section of its own
(`## 0.1.0-rc.1 - <date>`).

The release notes the app shows come from `CHANGELOG.md` embedded in the binary.
A build without `RELEASE_URL` (local `make build`, `go install`, the container
image) has no manifest URL and reports the check as unavailable until
`[updates] url` names one. `delta-agent update` recognises an install-script
install by the `.delta-agent.sha256` stamp `install.sh` writes beside the binary,
and prints the package manager's command instead for Homebrew and `go install`.

`install.sh` (`scripts/install.sh`) detects the OS and architecture (an
Apple silicon Mac under Rosetta still gets arm64; native Windows is told to
use WSL 2), finds the highest release through `latest.json`, downloads
the archive and `SHA256SUMS`, checks the sum, checks the signature when
`cosign` is installed (and then refuses a release without one), checks that the binary reports the expected
version, and moves it over `~/.local/bin/delta-agent` (`--dir` or
`DELTA_AGENT_INSTALL_DIR` picks another folder; `--from` installs from a folder
or mirror of one release's files). When that folder is not on `PATH` it adds it,
once, in the startup file of `$SHELL` (`startup_file`), and only prints the line
under `sudo`, for a shell it does not know, with `--no-modify-path`
(`DELTA_AGENT_INSTALL_NO_MODIFY_PATH=1`) and from `delta-agent update`. A server
that is running keeps its version until it is restarted.

**One-time setup**, in the public GitHub repository unless it says otherwise:

- **Public.** The installer, Homebrew, Go and the provenance need a repository
  that can be read without signing in. `verify-publication.sh` refuses a tag
  before that.
- **Actions** (Settings › Actions › General): allow GitHub's own actions and
  `sigstore/cosign-installer@*`, require actions to be pinned to a full-length
  commit SHA, set the workflow permissions to read-only, and require approval
  for first-time contributors. The workflows ask for the rest per job.
- **Tags** (Settings › Rules › Rulesets): a tag ruleset for `v*` that restricts
  creation, updates and deletion to the maintainers. A pushed tag publishes.
- **Environments** (Settings › Environments): `release` and `homebrew-tap`, each
  limited to deployment tags `v*`. Required reviewers on `release` make
  every publication wait for a person. GitHub creates a missing environment by
  itself, without protection.
- **Immutable releases** (Settings › General › Releases), optional: a published
  release's files and tag can then never change. The workflow attaches
  everything to a draft first, so it works with them.
- **Homebrew tap.** Make a public repository `homebrew-delta-agent` (Homebrew
  requires the prefix) under the same owner, with a README so that it has a
  default branch. Make a fine-grained access token for that repository
  alone with "Contents: read and write". In this repository set the Actions
  variable `HOMEBREW_TAP_REPO` (`<owner>/homebrew-delta-agent`) and, in the
  `homebrew-tap` environment, the secret `HOMEBREW_TAP_TOKEN`. Users install
  with `brew install <owner>/delta-agent/delta-agent`. Without the variable the
  formula is still attached to each release.
- **Signing** needs no key: the public Sigstore (Fulcio and Rekor) trusts
  GitHub Actions. Every release leaves a public entry naming the repository,
  workflow and tag. The signature names `release.yml`: renaming the file
  changes the identity (`SIGNER` in `scripts/release.sh`).

To check a release by hand:

```bash
cosign verify-blob --bundle SHA256SUMS.sigstore.json \
  --certificate-identity 'https://github.com/deltaagent-app/delta-agent/.github/workflows/release.yml@refs/tags/v1.4.2' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com SHA256SUMS
sha256sum --check --ignore-missing SHA256SUMS
gh attestation verify delta-agent_1.4.2_linux_amd64.tar.gz --repo deltaagent-app/delta-agent
```

**When a job fails**, use "Re-run failed jobs". `publish` replaces a draft that
a failed run left; once the release is published it refuses to publish the
version again. `tap` and `image` run on their own, so they can be repeated
without it. Publish a fix as a new version instead of moving a tag. To withdraw
a release, delete it and its tag on GitHub, and the image's version under the
organisation's Packages. Deleting the latest release makes GitHub choose
another: check that the one it chose has a `latest.json`.

## Releasing the container image

The public image is `ghcr.io/deltaagent-app/delta-agent`, for linux/amd64 and
linux/arm64. The release workflow's `image` job builds and pushes it for a
version tag, after the release itself is published.

| Git ref | Image tags |
| --- | --- |
| `v1.4.2`, the highest release | `1.4.2`, `1.4`, `latest` |
| `v1.3.7`, a fix to an older line | `1.3.7`, and `1.3` while it is that line's highest |
| `v1.5.0-rc.1`, a pre-release | `1.5.0-rc.1` |

The image's `delta-agent version` is the release's version (`1.4.2`). The job
runs `scripts/publish-image.sh`: the UI and the binary build on amd64 (Go
cross-compiles), and only the arm64 image's last stage, apt and the agent
CLIs, runs under QEMU. The image itself is not signed.

**Once, after the first push:** GitHub makes a new package private. Open the
organisation's Packages › `delta-agent` › Package settings, and change the
visibility to public (the organisation must allow public packages: Settings ›
Packages). Check there that the package is linked to the repository and that
the repository has the Write role under "Manage Actions access". The job
warns while the image cannot be pulled without signing in.

By hand, where Docker has the buildx plugin: `docker login ghcr.io`, check out
the tag in a clone of the public repository, and run
`scripts/publish-image.sh v1.4.2`. A branch needs `IMAGE` to name its registry.
`DRY_RUN=1` prints the tags and the build command, `PUSH=0` builds every
platform without pushing, and `BINFMT=1` first installs the QEMU emulators the
arm64 build needs (a privileged container; they last until the machine
restarts). The script refuses a tag that is not the checked-out commit, and a
tree with changes.

## The public website

`https://deltaagent.app/` (the home page and the documentation) and
`https://demo.deltaagent.app/` (the demo) are built and deployed from a
private repository of their own.
The home page's texts, the theme and the Cloudflare settings are there. What
the site shows of the app stays here:

| Here | On the site |
| --- | --- |
| `docs/site.json` | the documentation's sections, pages, titles and order |
| the Markdown it lists (`docs/user/`, `docs/configuration.md`, `docs/contracts/api.md`, …) | the documentation |
| `docs/user/assets/` | its images, and the picture for shared links (`demo.png`) |
| `web/` (`npm run build:demo`) | the demo |

The website shows the documentation of releases. So a change to it is not on the
site when it is merged here, but with the next release: the website's own
workflow looks for one once a day, then builds, checks and deploys. The release
before it stays in the site's version menu. A pre-release counts only until
there is a stable release, and a fix of an older line has to be added by hand.
To have a release on the site at once, or to follow a failed run, see "Deploying
from GitHub" in the website's README.md.

To see a page as the site shows it while you write, build the website from your
checkout: `APP_DIR=<this checkout> scripts/site.sh build`, then
`scripts/site.sh preview`.

`make docs` checks what the site would refuse: a page, link, anchor or image
that does not exist. Moving or renaming a page changes its address; the
website's home page links to some pages by their source, and its build says
which. `https://deltaagent.app/delta-agent`, the Go module path, is answered by
a Worker kept in another repository.

## Agent CLI compatibility job

`.github/workflows/agent-compat.yml` tries the latest
release of Claude Code, Codex, OpenCode and Antigravity CLI against `main`
every day, so a release that breaks Delta Agent is found before a user meets it. It runs
`scripts/agent-compat.sh`:

1. installs `@anthropic-ai/claude-code`, `@openai/codex` and `@opencode/cli`
   at `latest` into a private prefix (OpenCode 2 is `@opencode/cli`, the
   package OpenCode's own install script fetches; `opencode-ai` stopped at
   1.x) and Antigravity CLI through its official install script (`--dir`);
2. runs the recorded-screen and parser tests (`internal/prompt`,
   `termhost`, `vt`, `transcript`, `agentcheck`) and the matrix check;
3. asks each CLI for its version and sign-in the way setup and doctor do
   (`TestLiveAgentCLIs`), and notes a version outside the tested range;
4. runs `SMOKE_BACKEND=direct scripts/smoke.sh <agent>` for each agent in
   `AGENT_COMPAT_SMOKE` whose key is in the environment;
5. writes `agent-compat-report.md`, shown on the run's page. The run fails when
   a step failed, and carries a warning when a release is newer than tested.

The workflow has no keys, so it skips step 4, which spends tokens. Run that
locally: the head of the script names the variables. Start the workflow by hand
with `gh workflow run agent-compat.yml`, or run `make agent-compat` locally
(with `AGENT_COMPAT_INSTALL=0` it uses the CLIs on your PATH). A failure in step 2 means Delta Agent's own tests broke on
`main`; one in step 3 or 4 is the new release: follow "Support a new agent
CLI release" above.

## Debugging

```bash
curl -s http://127.0.0.1:8789/api/health | jq
curl -s http://127.0.0.1:8789/api/metrics | head
curl -N -H "Authorization: Bearer $TOKEN" http://127.0.0.1:8789/api/events/stream
scripts/server.sh logs -f
herdr session list
herdr session attach delta-agent
```

`$TOKEN` is the operator token your first sign-in showed (or a personal API
token); an instance with `[server] auth = "off"` needs no header. Health and
metrics stay public but still require an allowed Host. Health returns `503`
when herdr is unavailable; the HTTP server itself stays up.

SQLite (optional):

```bash
sqlite3 ~/.local/share/delta-agent/delta-agent.db
.tables
select id,status,agent_kind,title from task order by updated_at desc limit 10;
select id,attempt,status,workspace_id,pane_id from run order by started_at desc limit 10;
```

WAL is enabled, so reading while the server runs is safe. Do not write to the
database behind the server's back: the server notices any outside commit
(`PRAGMA data_version`, checked every 10 s), logs a warning and shows a
dashboard banner until it restarts.

Backups and exports:

```bash
./bin/delta-agent backup                 # compressed backup without the search index: <backup dir>/delta-agent-<ts>.db.zst
./bin/delta-agent backup --out /tmp/p.db # uncompressed; a .gz path uses the legacy gzip format
./bin/delta-agent export --out - | jq
./bin/delta-agent restore                # list backups with their schema versions
./bin/delta-agent restore NAME --check   # check one; change nothing
scripts/stop.sh && ./bin/delta-agent restore NAME && scripts/start.sh
scripts/stop.sh && ./bin/delta-agent db compact && scripts/start.sh # shrink after trim/retention
```

## Troubleshooting

| Symptom | Likely cause and fix |
| --- | --- |
| `bind: address already in use` | Another instance or program holds the port; `doctor` says which. `scripts/server.sh status`, then `scripts/stop.sh`, or change `--addr`. |
| UI says "not built" | `internal/api/dist` is empty. Run `make web` (or `make build`). |
| `401 unauthorized` | Sign-in is on, as it is by default. Open a link from `delta-agent token url`, or send `Authorization: Bearer <token>`. |
| `403 host_forbidden` | Accessing via a DNS name not in `[server] allowed_hosts`; loopback and the listen host are automatic. |
| `403 origin_forbidden` | Cross-origin mutation; use the same origin or add it to `allowed_origins`. |
| `400 invalid_path` | Trailing slash, `..`, or encoded separators. Use the canonical path. |
| `503 herdr_unavailable` | `herdr session list`, `./bin/delta-agent doctor`; the client retries in the background. Under the direct backend: `./bin/delta-agent host status` and `<data dir>/host.log`. |
| A task warns "agent status unknown" on the direct backend | The host's rules did not recognise the agent's screen (a changed agent UI). Open the terminal drawer; add a rule and a capture in `internal/termhost/status.go`. |
| Agent kind not installed | The binary is not on `PATH`; `doctor` prints the check. |
| `409 queue_full` | `[queue] max_concurrent` / `max_per_repo` reached by active tasks (review does not count). Wait for a turn to settle, stop a task or raise the limit. |
| `409 worktree_dirty` | The worktree has uncommitted changes. Commit, or cleanup with the explicit force flag if you mean to discard. |
| `409 merge_conflict` | Resolve in git; merge refuses to overwrite. |
| `409 dialog_changed` | The agent moved to another dialog. Refetch the task and answer again. |
| `409 rubric_incomplete` | Confirm the review checks, or use the explicit force path (recorded on the timeline). |
| `go test` fails on a locked DB | Tests should use `t.TempDir()`; check for a stray `delta-agent.db` in the package dir. |
| Stale `delta-agent.pid` | `scripts/start.sh` validates the pid; `scripts/stop.sh` removes stale files. |
| `scripts/stop.sh` prints "still shutting down" | The server is draining in-flight starts (a git worktree create, final state writes); `scripts/server.sh logs` shows what. Let it finish; `scripts/stop.sh --timeout 0` kills it, at the risk of a half-made worktree. |

## Operational notes

- Logs go to stderr (`text` or `json`); the start script appends to
  `server.log`. There is no built-in rotation — use your system tooling if the
  log grows.
- Metrics are Prometheus text at `/api/metrics`; counters reset on restart.
- Retention is destructive and off by default. Take a backup before enabling
  it.
- Delta Agent may start a headless herdr session, but it never stops one.
  The same holds for the built-in terminal host: only `delta-agent host stop`
  ends it, and with it every agent it runs.
  Stopping the platform stops the HTTP server, not the agents.
