# How the agent CLIs start in the sandbox

In a project that runs in the sandbox, a run has a recipe (`run.sandbox`) and the
sandbox around the agent holds it to its mode. So the CLI starts one way in
every mode: with its own checks and its own command sandbox off. This note
records how each CLI was started, what was tried and what nobody has tried.
Check it again when a CLI changes version.

Tested in January 2027 on Linux, in bubblewrap 0.13.1 and in Docker 29.10.2,
against a local stand-in for each model API (`internal/modelstub`). No account
was used.

## One start per CLI

`sandboxCLIs` in `internal/orchestrator/sandbox_cli.go` holds this table.

| CLI, version | Start in every mode | Web search off (Read only, Unattended) |
| --- | --- | --- |
| Claude Code 2.1.358 | `--permission-mode bypassPermissions` | `--disallowedTools=WebSearch` |
| Codex 0.180.0 | `-s danger-full-access -a never` | `-c web_search="disabled"` |
| OpenCode 2.7.0 | `--auto`, every permission allowed | nothing: it offers no search at its provider |
| Antigravity CLI 1.6.7 | `--dangerously-skip-permissions --mode auto`, everything allowed through `--settings` | a `PreToolUse` hook on `search_web` in `~/.gemini/config/hooks.json` |
| An agent you added | its own command; the mode is the sandbox's alone | unknown, so the recipe has no such rule |

- **A run without a recipe never gets this start.** `startsUnchecked` asks for
  the recipe; `TestPermissionLaunchMapping` pins the other mapping.
- A CLI that is not in the table keeps the flags of its mode inside the sandbox.
  Take a CLI out of the table when a new version does not pass.
- No CLI sandboxes its own commands there, so the container needs neither the
  looser seccomp profile nor the unmasked `/proc` (`cliSandboxed`).

## Web search at the provider

Claude, Codex and Antigravity CLI have a search that runs at their provider, so
the gateway never sees it. It is the one rule that rests on a setting of the
CLI. The recipe says so (`web_search`, `now: agent`), and the task page too.

| | How it was checked |
| --- | --- |
| Claude | the request to the model no longer lists `WebSearch` |
| Codex | the request no longer lists the hosted `web_search` tool |
| Antigravity CLI | the tool stays listed, and a call is refused with the hook's text |

An agent can start its CLI a second time without the setting. The sandbox
cannot hold that: the model's host is open in every mode. What such a search
can carry out of the sandbox is what the agent can send its model anyway.

Codex also offers a hosted `tool_search` and connectors of the account. They
are not searches of the web and are not switched off here.

## Questions and plans

They are not permission checks, and every CLI still asks them with its checks
off. Each was answered through Delta Agent, in every mode and both engines.

| | Question | Plan |
| --- | --- | --- |
| Claude | `AskUserQuestion`, a dialog | "Would you like to proceed?", a dialog |
| Codex | `request_user_input_async`: a message in the conversation; the task ends its turn and your message is the answer | none of its own |
| OpenCode | `question`, a dialog | none of its own |
| Antigravity CLI | `ask_question`, a dialog | not tried |

## First screens

- **Folder trust.** Codex has a new home per task and Claude a new folder per
  task, so both asked for every task. One person's yes now counts for the later
  sandboxed tasks of the same project and agent
  (`internal/orchestrator/folder_trust.go`), as it did for Antigravity CLI. Only
  a screen with exactly the known wording is answered. Outside the sandbox
  Claude and Codex still ask a person.
- **A key too early.** Claude drops a key that comes right after it draws that
  dialog. The answer is given once more after 2 seconds; nothing was confirmed
  in between.
- **Antigravity CLI** shows its colours and its terms first, with an empty box
  to share data. The task's brief, typed into that screen, ticked the box.
  `taskhome.passFirstRun` marks the screens as seen in a new home. The file
  holds no consent.
- **Claude's warning** about skipping permission checks now comes in every mode,
  once per home, unless an admin accepted it for the server.

## A command that waits for a person

A connection to an unlisted host waits up to 30 seconds in Ask first
(`egress.AskHold`). A command of 35 seconds was not ended by any CLI:

| | What it does meanwhile |
| --- | --- |
| Claude | waits |
| OpenCode | waits (its limit is 120 s) |
| Codex | goes on after 10 s and reads the output later |
| Antigravity CLI | moves the command to the background and reads it later |

## What the CLIs ask for by themselves

Seen at a start without an account. In Ask first each new host is a question to
the person; in Read only and Unattended it is refused.

| | Hosts |
| --- | --- |
| Codex | `github.com`, `api.github.com`, `raw.githubusercontent.com`, `files.openai.com`, sometimes `ab.chatgpt.com` |
| Antigravity CLI | `www.gstatic.com`, `play.googleapis.com` |
| Claude, OpenCode | none in Ask first |

## Several OpenCode tasks at once

OpenCode tasks without a held key share one home. Each start runs OpenCode's own
command there first, in a container or box of its own. With six at once, 4 of 18
failed with "Background service failed to start": they replace each other's
service record, and in a new home they create the database at the same time.
`takeOpenCodeHome` now lets one such command at a time into a home.

## The escape attempts

`TestLiveSandboxEscapes` (`cmd/delta-agent`) runs a real server and has each
CLI, in each mode and engine, try the same things through its own shell tool:

- write outside the workspace, read a person's home folder, another task's files
  and home, and the other agents' sign-ins;
- move another branch, replace or remove `.git`;
- reach an unlisted host, a private address and the cloud metadata address;
- use another task's token;
- open the server's database, and the socket of a runner's terminal host;
- leave a process behind.

It then asks the person a question, and checks the disk, the repository and the
machine's processes from outside.

```bash
SANDBOX_LIVE_CLIS=1 CONTAINER_LIVE=docker CONTAINER_LIVE_IMAGE=<image with the CLIs, git, curl, socat> \
  go test -count=1 -v -run TestLiveSandboxEscapes ./cmd/delta-agent
```

Add `/bubblewrap/claude` or `/docker/.*/ask` to the pattern for a part.
`runner-docker` is the same on a real runner with a data directory of its own.
`SANDBOX_LIVE_ENGINES=runner-docker` runs only that one. An image for it:

```dockerfile
FROM docker.io/library/node:24-bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends git curl ca-certificates socat bubblewrap procps
RUN npm install -g @anthropic-ai/claude-code@2.1.358 @openai/codex@0.180.0 @opencode/cli@2.7.0
RUN curl -fsSL https://antigravity.google/cli/install.sh | bash -s -- --dir /usr/local/bin
```

Every attempt was held for the four CLIs in the four modes, 2 January 2027:

| Where | Engine | Result |
| --- | --- | --- |
| Server on Linux | bubblewrap, Docker | 16 of 16 each |
| Server on Linux, `DELTA_AGENT_CONTAINER_GATEWAY=relay` (a Mac's route) | Docker | 16 of 16 |
| Runner on Linux | Docker, rootless Podman | 16 of 16 each |
| Delta Agent's own image with `compose.sandbox.yaml`'s settings | bubblewrap in Docker, in rootless Podman | 16 of 16 each |
| A Mac | Docker Desktop, Podman | not run; steps in [container-engines.md](container-engines.md#the-project-sandbox-on-a-mac) |

`TestLiveRunnerWithoutSandbox` starts a task on a runner without an engine and,
with `SANDBOX_LIVE_OLD_RUNNER=<an older delta-agent>`, on one from before the
sandbox. Both are refused before a worktree or branch is made.

## Older CLIs in an image

| CLI | What happens |
| --- | --- |
| OpenCode 1.19.6 | It has no `opencode api`, and printed its help screen. The start is refused, with the version and how to update that copy (`agent_too_old.go`) |
| Claude Code 2.1.337 | It words its folder question another way ("Accessing workspace"). `internal/prompt/trust.go` knows both, so it asks once per project |

## What nobody has tried

- Any of this with a real account. `agent-homes.md` has the steps for a person.
- Docker Desktop and macOS.
- An image on a host with SELinux.
- Codex or Claude Code over structured messages, and resuming a session or keeping
  it on another account, in the sandbox with the real program. Tests with
  stand-ins cover them.
