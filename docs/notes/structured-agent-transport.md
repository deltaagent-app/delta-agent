# Structured messages instead of the terminal screen

Status: **pilot for Codex, off by default** (`[agents] codex_app_server`).
Measured on 1 January 2027, on Linux, with the versions in the tables.
The rules the pilot keeps are in
[runtime-model.md](../runtime-model.md) (Codex over structured messages).

## Recommendation

Agents should follow one at a time, each behind its own setting, with the
terminal route kept for all of them.

| Agent | Advice | Through | Why |
| --- | --- | --- | --- |
| Codex | Keep the pilot; make it the default after a period of real use | `codex app-server` | Everything a task needs works without reading the screen |
| Claude Code | **Next** | `claude --print`, `stream-json` both ways, permission prompts over stdio | Approval, question, interrupt and resume after a kill all worked |
| OpenCode | After Claude Code | Its own HTTP server, not ACP | ACP cannot show its questions; the server offers them |
| Antigravity CLI | Wait | Undecided: ACP or `stream-json` | Only the handshake is tested; the rest needs a signed-in account |

Three reasons to go on, and two to go slowly:

- The screen parsers, the retyped briefs and the status rules exist only
  because the terminal is read. A new CLI release can break each of them.
- A request arrives with an id, its full text and the allowed answers. There is
  no highlight to move and no dialog to miss.
- The end of a turn and its error are messages, not a guess from a quiet screen.
- The person loses the agent's own terminal app. Slash commands and a takeover
  in the terminal do not work on this route.
- These interfaces change too. OpenCode calls its own experimental, and nobody
  promises that Codex's stays as it is.

## What the pilot found

| Question | Answer (codex-cli 0.180.0) |
| --- | --- |
| Is an open request delivered again when the server reconnects? | Yes, with the same id, while app-server lives. After app-server was killed it is gone and the turn reads `interrupted`. The bridge keeps app-server alive and remembers the request |
| Does it start without a terminal in a container? | Yes. In rootless Podman the container gets `-i` without `-t`; approval, questions, a server restart, interrupt and resume all worked there. Docker accepts the same options, but a whole task was not run on it |
| On a remote runner? | Not yet. The bridge would start there, but its socket is not relayed to the server. Such a run keeps the terminal app |
| Can a person and the server use one session safely? | **No.** Of two answers the first wins, which is harmless. But any client's `turn/start` sets the sandbox and approval policy of the whole thread, so an attached terminal app can lift the run's limits |
| Does Codex ask the person? | Only when told to. In a trusted folder `approvalsReviewer` defaults to `auto_review`, also with nothing configured |
| Does starting a thread change anything for the user? | With write access it records the folder as trusted in the user's configuration. The pilot starts every thread read-only and sends the policy with each turn |
| Can the agent's own commands reach the socket? | Only with network access in Codex's sandbox. On Linux the bridge therefore also refuses callers that descend from it |

Not tried live: a run under `[agent_user]`, and macOS, where the bridge checks
no caller beyond the permissions of the socket's folder.

Known limits of the pilot: a form an MCP server asks to fill in can only be
declined, a message that starts with `/` is plain text to the model, and a
message sent during a turn is refused, as on the terminal route.

## The other agents

| | Claude Code 2.1.358 | OpenCode 2.7.0, ACP | OpenCode 2.7.0, HTTP server | Antigravity CLI 1.6.7, ACP |
| --- | --- | --- | --- | --- |
| Approval | works | works | offered, not tried | not tried |
| Question to the person | works | **fails**: "couldn't be shown to the user in this client" | offered as a form, not tried | not tried |
| Interrupt | works | works | offered, not tried | not tried |
| Resume after a kill | works | works; the open request is lost | not tried | offered, not tried |
| Start | works | works | works; refuses a caller without the password | handshake works, then "Authentication required" |

"Offered" means the program's own description of its interface names it.

### Claude Code

It speaks over stdin and stdout, as app-server does, so the same bridge idea
fits: a process in the pane that holds the pipes and a private socket. What to
settle first:

- Whether hooks, skills, MCP servers and settings load as in the terminal app.
- That an unanswered permission prompt fails closed when the bridge dies.
- That usage still counts against the plan as the terminal app's does.

### OpenCode

ACP would be the cheapest route, but a task whose agent cannot ask a question
is a step back. The HTTP server lists open permission requests and forms, takes
prompts and interrupts, and sends events. It listens on a TCP port, so the
password must stay out of argv and of the agent's own commands, and a container
needs a way to reach it. Delta Agent already deals with that server for the
terminal app, which attaches to it.

### Antigravity CLI

Repeat the ACP probe with a signed-in account before deciding: approval,
question, interrupt, resume, and a subagent's request, which the terminal route
handles separately.

## Before the other agents start

1. Use the Codex route for real work for a while, with the option on.
2. Relay the bridge's socket for remote runners, or the two routes stay needed
   for one agent.
3. Generalise `internal/codexbridge` only when Claude Code's bridge is written.
   `agentRoute` in the orchestrator is the part that is shared already.

Tests of how each CLI starts should cover both routes of Codex.
