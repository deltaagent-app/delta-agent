# AGENTS.md

Delta Agent is a local control plane for coding agents: a Go server that makes
their work durable and reviewable (tasks, approvals, queue, worktrees,
knowledge, schedules, artifacts) and serves an embedded React SPA.
Agents run in herdr or Delta Agent's built-in terminal host.

## Commands

| Need | Command |
| --- | --- |
| Build: full (SPA + binary) / backend only | `make build` · `make build-go` |
| Run from source | `go run ./cmd/delta-agent serve --log-level debug` |
| Test, vet, format, all | `make test` · `make vet` · `make fmt` · `make verify` |
| UI (`/api` proxied to :8789) | `cd web && npm run dev` · `npm run dev:mock` (no backend) |
| Server | `scripts/start.sh` · `scripts/stop.sh` · `scripts/restart.sh --build` · `scripts/server.sh status\|logs -f` (through `delta-agent service` when it serves the same config) |
| Live end-to-end | `scripts/smoke.sh claude` |

Everything else (prices, compatibility matrix, releases, backup, the
terminal host): `docs/development.md`. Defaults: `http://127.0.0.1:8789`,
config `~/.config/delta-agent/config.toml`, data and `server.log` in
`~/.local/share/delta-agent/`.

## Layout

```
cmd/delta-agent/                      CLI: serve, host, runner, doctor, service, backup/restore
internal/orchestrator/                the task engine: lifecycle, queue, context, runs
internal/api/                         HTTP, SSE, auth, the embedded SPA
internal/store/                       SQLite, migrations
internal/{herdr,termhost,vt}/         runtime client, built-in terminal host, its emulator
internal/{runner,runnerapi,tunnel}/   remote runners
internal/{transcript,prompt}/         agent log adapters, TUI dialog parser
web/                                  React SPA
```

Every package: `docs/codebase.md` (Package map). Where a change starts:
`docs/change-map.md`.

Layering: `cmd → api → orchestrator → the rest`; the API never touches SQLite
or herdr itself. The orchestrator never imports `termhost`; the server never
imports `runner` (it uses `tunnel` and `runnerapi`). `model` imports only
`i18n`; a package the map marks stdlib-only stays so. `web` talks only
HTTP/SSE.

## Invariants

Before changing roles, the task lifecycle, pause, run isolation, sign-ins, the
runtime backend or remote access, read its subject in `docs/runtime-model.md`.

- Lifecycle: `queued → starting → running ⇄ needs_input`, then `review`;
  exit → `failed`; any → `stopped`. One run per attempt; retry resumes, else
  starts fresh once.
- Only a human marks a task or issue done. A settled turn becomes `review` (or
  `waiting` while background work or subtasks run), and `review` is never
  finished. Six exceptions stay as narrow as they are: unattended automation
  tasks (`automation_done.go`), a task that an Agent-mode agent on Autopilot
  started, merged and marked done once every check passed on that very commit
  (`thread_finish_action.go`; each condition fails closed; it closes the issue
  too, but only a step of a plan the person approved: `thread_plan_close.go`),
  a question about the code that such an agent asked, answered in
  `read_only` with nothing changed (`question_done.go`), a task whose
  request a person merged on the Git host with its last commit in it and
  nothing left open, in a project where a person switched that on
  (`merged_done.go`; unknown is not met), a task that an Agent-mode agent
  started and judges done, whose owner allows that agent this, with its work
  merged or none and nothing open (`thread_close_action.go`: the server's facts
  come on top of the judgement; it leaves the issue open), and an issue that
  such an agent judges done, under a permission of its own, with a linked task
  done, all their work merged, no task or sub-issue open and never reopened
  (`thread_close_issue.go`; unknown is not met). A rubric blocks done until its
  checks are confirmed or forced (the force is recorded).
- Every path that starts agent work checks `pausedFor`.
- A project is the tenant; a null `project_id` means unfiled, not shared. A
  run token is an agent confined to its task's project.
- `task.context` (role, skills, memories, rubric; 16 KiB cap) is rendered once;
  library edits never rewrite it. The brief stays in `task.prompt`.
- Run isolation fails closed: a container, agent-user or held sign-in failure
  fails the start, never falls back to the operator. Only the memory scope
  degrades to what the host offers.
- Processes an ended run left behind are killed only in scopes carrying this
  data dir's mark (`ownsScope`), never in one this server, the runner or the
  runtime runs in. A run held at `memory.high` gets the limit lifted, never a signal.
- Agents live in herdr and the terminal host: app code never stops or restarts
  them. `replaceStaleHost` acts only on a host with no workspace (checked in
  the host, under its lock). A running host keeps its old code: stop it (no
  live tasks) to try `termhost` or `vt` changes.
- Keep what unset means: no `[runtime] backend` is herdr, no `[server] auth`
  keeps an install that already ran open.
- herdr allows 8 control connections: keep herdr calls bounded.
- `[server] public_url` or a non-loopback listener requires a token
  (`CheckExposure`).
- A state change writes a timeline `event` and publishes SSE; the UI trusts
  neither alone. SSE has no replay: reconnect means resync.
- SQLite has one connection: release it before calling herdr or git, and wrap
  multi-statement SQL in a transaction. Migrations are numbered, additive,
  safe on an existing DB and never edited once shipped. Applying one copies
  the DB first and older builds then refuse it (`SchemaTooNewError`); going
  back means restoring the copy.
- Secret and connection values are write-only: never returned, logged,
  exported, on the timeline or in argv. A task reads personal secrets only
  through `taskOwner`. `secrets.key` and the admins' key slots change only
  through `secretbox` and `syncKeySlot`/`dropKeySlot`, keeping the last slot.
- Artifact HTML is untrusted and always sandboxed.
- Retention deletes for good; backups are the only undo.
- Agent-output parsers are forgiving, never write, and strip their block.

Detail behind each: `docs/runtime-model.md`, `docs/conventions.md` (Gotchas).

## Changing code

- Go 1.27, stdlib first: `context.Context` first, `slog`, sentinel errors
  (`ErrInvalid`, `ErrNotFound`, `ErrConflict`, `ErrUnavailable`) mapped in
  `internal/api`.
- A handler decodes, calls one orchestrator method and maps the error; task
  mutations return a full `TaskView`.
- A new route needs its role (`internal/api/roles.go`; an admin route also a
  human gate in `caller.go`), a `projectScopes` entry (`membership.go`), a
  `workFeatures` entry (`work_features.go`), an
  entry in `internal/api/openapi.json` (its drift test fails otherwise),
  `web/src/lib/api.ts`, a mock fixture in `web/src/lib/mock.ts` and
  `docs/contracts/api.md`.
- A new column or table: a numbered migration, store repo, model, API type.
- A change its users notice adds a file in `changelog.d/` (its README has the
  form), never a line in `CHANGELOG.md`: parallel branches conflict there.
- A new config option: `internal/config/config.go` (struct, defaults,
  `finalize`, `writeDefault`) and the README.
- A new launch step stays machine-aware (`orchestrator/host.go`) so runners
  take it.
- Kept in step: the permission mapping (`permissions_test.go`) and the README
  table; `dialog_rules.go` and `web/src/lib/dialogRules.ts`; the herdr client
  and `docs/notes/herdr.md`; `tokens.css` and `signalBoxTheme.ts`
  (`npm run theme:build`, then `theme:check`).
- A changed built-in skill bumps `builtinSkillVersion`; a new dialog capture
  is listed in `internal/prompt/testdata/fixtures.json`.
- Unix-only code, tests too, goes in a `//go:build unix` file with a `!unix`
  twin (`internal/checkrun/proc_unix.go`).
- UI: Astryx components, dialogs through `components/Dialog.tsx`, no CDN
  requests; text in `web/src/i18n/messages/en.json` through `t()`; dates,
  numbers and costs through `lib/format.ts`. Follow `DESIGN.md`: colour means
  state, keyboard-operable, fits 1440×900 and 390×844. Details:
  `docs/conventions.md` (Frontend).
- `main` takes only pull requests, through the merge queue
  (`docs/development.md`, Branches and merging). A pushed branch is public:
  no ticket ids (an example is `ABC-12`), real names or paths, in commits,
  comments, docs, fixtures and pull requests too (`make check-private`).

## Verify before handing back

```bash
gofmt -l internal cmd                     # prints nothing
make vet && make test                     # when scripts/changed-packages.sh lists a package
make race-changed                         # goroutines, channels, locks, atomics, timers, shared state
cd web && npm run typecheck               # web/ changed
cd web && npm test && npm run i18n:check  # i18n, lib/format.ts or messages changed
make messages                             # an i18n.Define changed
make build                                # embedded assets changed
make cross                                # Unix-only calls; not in make verify (~14 min cold)
scripts/smoke.sh claude                   # lifecycle changed
```

- Full `make race` (15–65 min) only when asked, or for changed locking or
  goroutine ownership in `store`, `events`, `herdr` or `termhost`.
- A failure in a package you did not change: rerun that one test once, then
  report it:
  `go test -race -gcflags='modernc.org/...=-d=checkptr=0' -run '^TestName$' ./internal/<pkg>`.
- After changing `web/src`, restart with `--build`: `--build-go` keeps the old
  SPA under the current version string.
- Leave no dev server or task running unless asked.

## Docs

`README.md` features · `docs/glossary.md` UI terms (the app's Help; a new or
renamed concept goes here) · `docs/runtime-model.md` run-time rules ·
`docs/change-map.md` where a change starts · `docs/architecture.md` flows,
data model, security · `docs/codebase.md` package and file map ·
`docs/development.md` setup, commands, recipes, debugging ·
`docs/conventions.md` rules and gotchas · `docs/contracts/api.md` HTTP
contract · `docs/notes/` herdr protocol, container engines · `docs/guides/`
remote access, translations ·
`PRODUCT.md`, `DESIGN.md` product and visual system.

## Editing this file

You may edit this file, but every line is sent with every agent request, so
it holds only what most tasks need. Before adding a line, check that it
applies to most tasks and is not already in a doc or plain from the code.
Otherwise put it in the right file under `docs/` and add a one-line pointer
here only when agents must find it. Prefer tightening an existing line to
adding one. `delta-agent doctor` warns above 16 KiB or 300 lines.
