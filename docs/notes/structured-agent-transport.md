# Structured messages instead of the terminal screen

Status: **pilots for Codex and Claude Code, off by default** (`[agents]
codex_app_server` and `claude_stream_json`).
Measured on 1 and 2 January 2027, on Linux, with the versions in the tables.
The rules the pilots keep are in [runtime-model.md](../runtime-model.md)
(Codex and Claude Code over structured messages).

## Recommendation

Agents should follow one at a time, each behind its own setting, with the
terminal route kept for all of them.

| Agent | Advice | Through | Why |
| --- | --- | --- | --- |
| Codex | Keep the pilot; make it the default after a period of real use | `codex app-server` | Everything a task needs works without reading the screen |
| Claude Code | Keep the pilot; make it the default after a period of real use | `claude --print`, `stream-json` both ways, permission prompts over stdio | Everything a task needs works without reading the screen, once the person trusts the folder |
| OpenCode | **Next** | Its own HTTP server, not ACP | ACP cannot show its questions; the server offers them |
| Custom agents | Built: `protocol = "acp"` | ACP | They have no route of their own here, and a terminal shows neither their tool calls nor their usage |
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
| On a remote runner? | Yes. The bridge runs there and its socket is relayed through the runner's connection. A lost connection does not end the run. A runner of an older version keeps the terminal app |
| Can a person and the server use one session safely? | **No.** Of two answers the first wins, which is harmless. But any client's `turn/start` sets the sandbox and approval policy of the whole thread, so an attached terminal app can lift the run's limits |
| Does Codex ask the person? | Only when told to. In a trusted folder `approvalsReviewer` defaults to `auto_review`, also with nothing configured |
| Does starting a thread change anything for the user? | With write access it records the folder as trusted in the user's configuration. The pilot starts every thread read-only and sends the policy with each turn |
| Can the agent's own commands reach the socket? | Only with network access in Codex's sandbox. On Linux the bridge therefore also refuses callers that descend from it |

Not tried live for either agent: a run under `[agent_user]`, and macOS, where the bridge checks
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

Built as a pilot: `internal/agentbridge/claude.go`,
`internal/orchestrator/claude_session.go` and `claude_dialog.go`.

| Question | Answer (Claude Code 2.1.358) |
| --- | --- |
| Do hooks, skills, MCP servers, plugins and settings load? | Yes, as in the terminal app |
| Does anything load that the terminal app would ask about first? | **Yes.** In a folder nobody trusted, the repository's hooks and MCP servers ran without a question, and in a trusted folder its unapproved MCP servers did. Such a run therefore keeps the terminal app |
| And imports of a CLAUDE.md from outside the folder? | Left out without a word when the person never approved them |
| Does an unanswered request fail closed? | Yes. When stdin closes, the tool is denied and Claude ends |
| Does usage count against the plan? | Yes, as the terminal app's does. With `ANTHROPIC_API_KEY` set, that key is billed |
| Can a person go on in the terminal app? | Yes, after the run has stopped: `claude --resume` opens the same conversation, and a retry with the setting off does the same |
| Does work in the background still count? | Yes. The task waits, and Claude starts a turn by itself when the work is done |
| Does it run in a container? | Yes, in rootless Podman against `scripts/stub-model-api.py`: resume, a follow-up and a server restart. Approvals and a real model were not tried there |
| What does Claude confirm at the start? | The permission mode, before any message |
| Which requests can come? | `can_use_tool` only was seen. The shape of an MCP server's form is not documented, so any other request is refused |

Known limits: commands that open a screen of their own (`/model`, `/config`)
need the terminal app, and a message during a turn is refused. On a remote
runner only the tests with a scripted Claude ran.

### OpenCode

ACP would be the cheapest route, but a task whose agent cannot ask a question
is a step back. The HTTP server lists open permission requests and forms, takes
prompts and interrupts, and sends events. It listens on a TCP port, so the
password must stay out of argv and of the agent's own commands, and a container
needs a way to reach it. Delta Agent already deals with that server for the
terminal app, which attaches to it.

### Custom agents over ACP

Checked with OpenCode 2.7.0 as `opencode acp` on a scripted model: a permission
approved and another rejected, a follow-up, an interrupt, a server restart with
a request open, a resume in the same session, and the usage of every turn. In a
podman container the same ran with a scripted agent. Goose and GitHub Copilot
CLI were not run.

The project's MCP connections go along when the session is opened: a `stdio`
one always, an `http` or `sse` one when the agent announced that transport in
`mcpCapabilities`. The task's model is set right after, through the setting of
the session that holds the model (`session/set_config_option`). Checked with
OpenCode 2.7.0 on a scripted model, on the host and in a podman container: on a
new and on a resumed session the chosen model answered, and a `stdio` and an
`http` server got their credentials and returned a result.

Known limits: in a project with the sandbox the agent gets no MCP servers, as
it is not given the run's gateway; the protocol has no way to approve a server's tools in advance,
so **Auto-approve tools** does nothing here; the effort is not chosen through
the protocol (`thought_level`); and what the agent asks beside permissions is
refused.

### Antigravity CLI

Repeat the ACP probe with a signed-in account before deciding: approval,
question, interrupt, resume, and a subagent's request, which the terminal route
handles separately.

## Before the other agents start

1. Use the Codex and Claude Code routes for real work for a while, with the
   options on.
2. An agent over stdin and stdout is a `dialect` in `internal/agentbridge` and a
   `bridgeAgent` in the orchestrator. OpenCode's HTTP server needs a bridge that
   holds its port and password instead.

Tests of how a CLI starts should cover both of its routes.
