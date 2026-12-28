# Runbook: verify Codex live on the built-in terminal host

Status: **Smoke tested with codex-cli 0.179.0.** The separate Codex doctor
check remains unverified. See [Result](#result).

## Why

The built-in terminal host (`[runtime] backend = "direct"`, `delta-agent host`)
reports an agent's status from its own screen rules in
`internal/termhost/status.go` (`classifyCodex`). herdr's detection rules are
not used there. `TestClassifyFixtures` and `TestClassifyCodexStartup` in
`internal/termhost/status_test.go` replay [recorded screens](../compatibility.md#codex)
for startup, folder trust, approvals, idle and working. The working capture
exercises the timer rule without relying on the terminal title.

The host also adds two gates that herdr does not have. Both depend on these
rules, so a wrong rule shows up as a stuck or failed task, not as a bad
label:

- **No early idle.** `agent.prompt` answers `agent_not_ready` until the
  agent's input UI has been recognised once (`composer_idle`: the input box
  of a configured session; the bare launch box, an early `prompt_idle`, only
  after 10 s quiet).
- **Stalled prompt.** `agent.prompt` fails with `agent_prompt_stalled` when
  neither `working` nor `blocked` shows up within 5 s of Enter
  (`title_working` or `timer_working`).

## Done when

Either of these:

1. `delta-agent doctor --e2e --agent codex` and
   `SMOKE_BACKEND=direct scripts/smoke.sh codex` both pass on the direct
   backend, **or**
2. the rules are fixed against real Codex screens. The captures go in as
   fixtures and both commands then pass.

In both cases, record the Codex version you tested in the "Result" section at
the end of this file.

## 0. Prerequisites

```bash
codex --version                 # note the version for the result section
codex login status || codex login   # must be signed in; login is interactive
go version                      # 1.27.x
uname -s                        # Linux or Darwin (macOS)
```

Two Codex facts the rules rely on, from `docs/notes/herdr.md`:

- Delta Agent starts Codex with `--no-daemon`, so the session runs in the pane.
- Codex may show a **folder trust** dialog and an **update available**
  dialog at startup. The smoke script answers both through the API.

Build from the branch being verified:

```bash
make build
```

## 1. Doctor end-to-end on the direct backend

`doctor` reads the runtime backend from its config (and any stored
`runtime.backend` override in that database). Point it at a throwaway
config and data dir so the run cannot reach the live host or the live
database:

```bash
SCRATCH=$(mktemp -d)
cat > "$SCRATCH/config.toml" <<EOF
[runtime]
backend = "direct"

[storage]
data_dir = "$SCRATCH/data"
EOF

./bin/delta-agent doctor --config "$SCRATCH/config.toml" --e2e --agent codex
```

If no host is running, `--e2e` starts one on `$SCRATCH/data/host.sock`.
Check that the header prints `backend      direct (built-in terminal host)`.
Afterwards, stop that host. Use the same config so you stop only this host
and not the live one:

```bash
./bin/delta-agent host status --config "$SCRATCH/config.toml"
./bin/delta-agent host stop   --config "$SCRATCH/config.toml"
```

## 2. Smoke test on the direct backend

```bash
SMOKE_BACKEND=direct scripts/smoke.sh codex
```

The script brings up its own server, host and repository, and cleans them up
when it finishes. It passes when the task settles in `review` and Codex's
reply says `OK`. On a failure it keeps the evidence (`server.log`,
`host.log`, `answers.log`, the task, the last screen) in
`~/.local/state/delta-agent/smoke/<time>-codex-basic-<pid>/`.

Run it at least **twice**. Startup dialogs (trust, update) show up only on
the first run in a fresh folder or after an update, and the steady-state path
behaves differently.

If both steps pass, go to step 5. If either fails, go to step 3.

## 3. Find the failure in the evidence

| Symptom (server.log / timeline) | Rule that is probably wrong |
| --- | --- |
| `agent_not_ready` until timeout, Codex visibly waiting for input | idle: `composer_idle` (`codexComposerReady`) / `prompt_idle` (`codexPromptRE` = `^›`) |
| `agent_prompt_stalled` while Codex visibly works | working: `title_working` (`codexSpinnerRE` on the title) or `timer_working` (`codexTimerRE`) |
| Task goes to `review` mid-turn | working rule misses the screen, or idle matches too early |
| Task hangs in `running` while a dialog is on screen | blocked: `strong_blocker` / `weak_blocker` / `trust_directory` / `startup_update` |
| Task parks as `needs_input` with no dialog visible | a blocked rule matches too broadly |

The kept `host.log` and the last-screen file show what Codex had drawn.

## 4. Capture real Codex screens and fix the rules

Capture each state from a host while Codex runs in it. Start a host in the
foreground on a scratch socket:

```bash
./bin/delta-agent host --socket "$SCRATCH/h.sock" --log-level debug
```

In another shell, use this script to drive and read it. It speaks the herdr
wire format: one JSON object per line. Save it as
`$SCRATCH/hostctl.py`:

```python
import json, socket, sys
sock_path, method, params = sys.argv[1], sys.argv[2], json.loads(sys.argv[3])
s = socket.socket(socket.AF_UNIX); s.connect(sock_path)
s.sendall((json.dumps({"id": "1", "method": method, "params": params}) + "\n").encode())
buf = b""
while not buf.endswith(b"\n"):
    buf += s.recv(65536)
print(json.dumps(json.loads(buf), ensure_ascii=False, indent=1))
```

```bash
H="$SCRATCH/h.sock"; P="python3 -I $SCRATCH/hostctl.py $H"
$P workspace.create '{"cwd":"'"$SCRATCH"'","label":"codex"}'           # note root_pane.pane_id, e.g. w1:p1
$P agent.start '{"name":"cx","kind":"codex","pane_id":"w1:p1","args":["--no-daemon"]}'
$P agent.get '{"target":"cx"}'                                         # agent_status + terminal_title
$P agent.read '{"target":"cx","source":"visible","format":"ansi"}'     # the screen, with SGR
$P agent.prompt '{"target":"cx","text":"count slowly to 50 using a shell loop with sleep 1"}' 
```

The parameter shapes are in `internal/herdr/types.go` (`AgentStartParams`,
`AgentReadParams`, `AgentPromptParams`). The host serves the methods listed
under "Built-in terminal host" in `docs/notes/herdr.md`.

For each state, save the `read.text` field of `agent.read` (format `ansi`)
to `internal/prompt/testdata/codex_<state>.ansi`. Also note the
`terminal_title` that `agent.get` returns at that moment. The rules read the
title first, and the fixture files do not record it.

| Fixture | How to reach it | Expected status |
| --- | --- | --- |
| `codex_idle.ansi` | startup finished, input box empty | idle |
| `codex_idle_after_turn.ansi` | after a reply finished | idle |
| `codex_working.ansi` | `agent.prompt` "count slowly to 50 using a shell loop with sleep 1" and read mid-turn | working |
| `codex_working_tool.ansi` | while a shell command runs | working |
| `codex_update.ansi` | update dialog, if your version shows one | blocked |
| `codex_trust_<version>.ansi` | new folder, if the trust dialog's wording changed | blocked |

Use `agent.send_keys` (or the `pane.send_text` method) to answer dialogs
while capturing.

Then:

1. Add the captures to `TestClassifyFixtures` in
   `internal/termhost/status_test.go`. A title-dependent case goes in the
   table-driven test that takes a title (the `"codex spinner"` row shows the
   form). Pass the recorded title there.
2. Fix `classifyCodex` until every case passes. Keep the rules forgiving:
   add alternatives and do not tighten existing matches. The older captures
   must keep passing.
3. Make sure the prompt-parser tests still read the existing captures
   (`internal/prompt`).

```bash
gofmt -l internal cmd
go vet ./... && go test ./internal/termhost ./internal/prompt
make test
```

A running host keeps the code it started with. Stop every host you started
(`host stop` with the scratch socket or config) **before** you re-run steps 1
and 2 against the fixed binary. Rebuild first with `make build-go`, or with
`make build` if the web UI changed.

## 5. Record the result and close out

- Fill in the section below: date, Codex version, herdr protocol, the
  results of both commands, and which rules changed, if any.
- Update `docs/notes/herdr.md` ("Built-in terminal host") if a Codex
  behaviour turned out different from what it says.
- Clean up: `rm -rf "$SCRATCH"`, and confirm that no scratch `delta-agent host`
  process is left (`pgrep -af 'platform host'`). Do **not** stop the live
  host or the herdr server.
- Report the result: what was wrong, what changed, and how it was
  verified. Only the human closes the issue.

## Result

| Field | Value |
| --- | --- |
| Date | 18 Dec 2026 |
| Codex version | 0.179.0 |
| Delta Agent | A development build of that date; a later one for the repeat |
| Built-in host protocol | 22 |
| `doctor --e2e --agent codex` (direct) | Not run. Doctor sends Down then Enter for folder trust. The captured dialog already selects “Trust and continue” and Down selects “Back to Agent Command Center”. |
| `SMOKE_BACKEND=direct scripts/smoke.sh codex` (run 1 / run 2) | Both reached review with an `OK` reply. The version verdict changed from `new` to `ok`. |
| Rules changed | None for Codex |
| Fixtures added | `codex_179_startup`, `codex_179_trust`, `codex_179_idle`, `codex_179_working` |
