# Archived agents, subtasks and custom agents

Agents belong to [Agent mode](/docs/user/concepts/agent-mode.md): you talk to
one there, and it can file issues and start tasks for you. In Work you brief a
task for an agent platform, such as Claude Code or Codex, with an account, a
model and what the [library](/docs/user/concepts/library.md) holds.

Work used to have agents of its own, called **named agents** (*profiles* in the
API). An upgrade archives them. Nothing is deleted, and what used one keeps its
settings.

## Archived agents

**Settings › Archived agents** (`/settings/archived-agents`) lists the named
agents a project had, with their role, instructions, skills, memories, rubric
and defaults. They can be read, not used, changed or restored. Copy the
instructions of one you miss into a new agent: **Set up agents** opens the
[guided setup](/docs/user/concepts/agent-mode.md) in Agent mode, which
proposes agents for the project.

A notice says this once per person and project. Old links (`/agents`,
`/settings/named-agents`, one agent's page, Project setup) open Agent mode,
where the same notice leads to the archived agent.

### What happened to what used one

| Where | After the upgrade |
| --- | --- |
| Schedule, trigger | Keeps running with the same settings, as **Settings kept from** the agent |
| Schedule or trigger whose agent was archived already, is gone or belongs to another project | Its runs were refused before. It is switched off and says why; check it and turn it on. A trigger that files issues keeps running |
| Queued task | Starts as it was: same context, platform, account, model and permission mode |
| Finished, stopped or failed task | Still names its agent. A retry or follow-up keeps the agent's settings |
| Issue assigned to one | Unassigned, with a note in its activity that names the agent |
| Memory of one agent | Stays in the Library, where you can move it to the project |
| Learning one proposed | Waits in the inbox; you choose where it goes |
| Skill, rubric | Stay in the Library |
| Bake-off, Insights, webhook of an old task | Still name the agent |
| Pack with agents | Imports without them and their memories, and says so |
| API, CLI or MCP call that names one for new work | Refused with a message that says what to use |

### Settings kept from an agent

A schedule, trigger or task holds a copy of what its agent gave: role,
instructions, skills, memories, rubric, Claude account, Delta Agent core and
compaction window. Its own agent platform, model, effort, worktree and
permission mode stay what they were, so no run gets more permissions than
before. A model set to a family, such as "Opus, newest", still follows the
newest version.

Open the schedule or trigger to read them under **Settings kept from** the
agent. The fields of the form win over them, as they won over the agent.
**Remove** takes all of them off when you save. They cannot be edited: put a
new instruction in the prompt.

Skills and memories are read from the Library at each run, so an edit there
reaches the next run and an archived one is left out.

## How a task's context is composed

Task creation accepts `skill_ids`, `memory_ids` and `rubric_id`.
The composed context is rendered once, stored in the task's context, and
delivered ahead of the user's brief. Later library edits never rewrite an old
task. A queued task's context is rendered again when its skills, memories or
rubric are edited.

The context has a 16 KiB cap. It prioritizes, in order:

1. the role and instructions kept from an archived agent, if any, the
   definition of done, skills, memories and learning capture;
2. Delta Agent's sections: subtasks, work tracking, API and artifact guide
   pointers.

Delta Agent's sections are left out first when the context is trimmed, and
the conversation says what was trimmed. Delta Agent's built-in guides are
listed by their file in `.delta-agent-artifacts/skills/`, not inlined.

## Subtasks

An agent can hand part of its work to another run by ending its reply with
a `delta-agent:subtask` block. With the **Subtasks** module on, any task in a
project can delegate any number of subtasks; only a subtask cannot delegate
further. The block names:

- `agent`: the task's own agent kind, such as `claude` (required);
- optional `key`, `title`, `after:` sibling key, `worktree:` choice, `model:`
  and `effort:`;
- then the brief after a `---` line, which also gives the subtask its role.

A block that still names an archived agent does not start. The conversation
says so, and which line to write instead.

Delta Agent strips the block from the visible reply and starts a child task
through the normal queue. It has a fresh context and does not take over the
settings a schedule kept for its parent. A subtask of a task with its own
worktree gets one too, unless the block says `worktree: no`. Its
branch starts from the last commit on the parent's work branch and merges
back into that branch, not into `main`; a pull or merge request targets it
too, so push the parent's branch first. You can merge while the parent's agent
is idle between turns. A subtask in another repository or on another machine
than its parent uses the usual base. A subtask always runs on the parent's agent kind and, on
a Claude account, the parent's account, so a task under a second Claude
account delegates on that account too.

A Claude or Codex parent picks each subtask's model (one version, or a
family's newest) and effort; its context lists the choices and warns it not to
start a subtask on a more expensive model than the parent's unless needed. A
line left out takes the parent's value. A model that you
[blocked](/docs/user/concepts/usage-limits.md#subscriptions-and-models-you-prefer-or-block)
is refused when the agent names it, with the reason in the conversation. An OpenCode or Antigravity CLI parent's subtasks always run with its
model and effort.

### Following subtasks

- The parent conversation shows what started, with agent, account, model and
  effort (or why a block did not start), the task rail lists the subtasks
  with their status, and the parent gets a status line when each one is
  ready for review, fails, is stopped or is marked done.
- The parent enters `waiting` (not `review`) while any subtask is still
  queued, starting, running, needs input or waiting. It moves to `review`
  once every subtask is in review, done, failed or stopped. A subtask that
  starts again (a retry) moves a parent in review back to `waiting`.
- On the dashboard a running subtask hangs under its parent on a tree; the
  parent shows a lamp per subtask and a tally, and the Tasks list draws the
  same tree within each status group.
- Every subtask is reviewed and closed by you like any task. Nothing is
  reported back to the parent agent automatically, except by subtasks that
  work on [sub-issues](/docs/user/concepts/issues.md) of the parent's issue. When a subtask is in
  review or done, **Send outcome** on its row in the parent's Subtasks panel
  (or **Send outcome to parent** on the subtask page) previews a message
  headed `Subtask outcome: <key>` containing the final reply (up to 8 KiB),
  artifacts, changed files, definition-of-done verdicts and, when the parent
  runs in the sandbox, the branch to look at. Edit it and
  optionally mark the subtask done in the same step. Every message wakes the
  parent's agent for a turn that reads its whole context again.
- The dialog ticks every other finished subtask not yet sent (up to eight
  per message; untick any to leave out). It reports when the parent's agent
  last worked, how many tokens of context it holds, how long its prompt cache
  stays warm, and how many subtasks are still running. If the parent has
  idled past its cache (an hour, or five minutes for Claude), a caution says
  the message makes it rewrite context into the cache. **Send all outcomes**
  opens the same dialog with the next eight.
- The parent's agent must be idle. A mid-turn agent asks you to try again
  when it settles; a parent with no live agent (stopped, done, failed)
  offers a follow-up prefilled with the outcome. Each row shows when its
  outcome was sent; sending again asks first.
- `[agents] subtasks = false` turns delegation off everywhere. With the
  Subtasks module off (stored as `fleet`), new tasks are not told how to
  delegate, and subtask blocks are refused and noted in the conversation
  (`subtask.refused` with `reason: module_off`).

## Custom agent kinds

`[[agents.custom]]` lets herdr or the built-in terminal host launch a kind
the platform has no built-in descriptor for. A minimal entry has `kind`,
`binary` and `args`. Such kinds remain terminal-only (watch them in the
terminal drawer or herdr) and do not advertise `resume` or `approvals`,
because their TUI behaviour is unknown. To get a native conversation view,
usage accounting, resume, status rules, model flags or approvals for a
non-built-in CLI, add one of:

- `preset = "gemini" | "goose" | "copilot" | "amp" | "aider"` for a built-in
  community adapter descriptor (individual fields may still be overridden).
- `adapter_file = "/path/to/adapter.json"` (or `.toml`) with `launch`,
  `transcript` (`format = "jsonl"`), `status` regexes and `dialog` allow
  labels.
- `protocol = "acp"` for a CLI that speaks the Agent Client Protocol
  (JSON-RPC 2.0 over stdio). `binary` and `args` are then the command that
  starts it in that mode, such as `opencode acp`.

```toml
[[agents.custom]]
kind = "goose"
binary = "goose"
preset = "goose"
```

An ACP agent has no terminal app. Its task shows messages, thinking, tool
calls, usage and permission requests from what the agent reports; the terminal
view does not. Some things are the agent's own:

- **Sign-in.** Sign in with its own command first, on the machine, as the user
  or in the container the task runs in. For a project with
  [the sandbox](/docs/user/concepts/permissions.md#the-sandbox-of-a-project) on,
  `delta-agent container login <kind> --sandbox` starts it in the home that its
  tasks share there. A start without a sign-in fails and says so.
- **What it asks.** Delta Agent shows every permission the agent asks for and
  decides none of them itself, but the agent's own configuration says when it
  asks. Goose asks nothing by default: set its `GOOSE_MODE` to `approve` or
  `smart_approve`. For a limit that does not depend on the agent, use
  the sandbox or [container isolation](/docs/user/guides/container-isolation.md).
  The sandbox does not switch these questions off, in any mode: where nobody
  should have to answer, set the agent to ask nothing.
- **Model.** Type the model id in the task's **Model** field, as the agent
  itself names it. Delta Agent selects it when the session opens. A new task
  fails when the agent does not offer that model, and the error lists the
  models it does offer. An agent that does not let others choose its model
  runs on the one in its own configuration, and the conversation says so. Set
  `model_flag` where its ACP command takes the model as a flag.
- **MCP servers.** The agent gets the project's MCP connections, on a new and a
  resumed session. It always takes `stdio` servers; one over `http` or `sse` is
  left out when the agent does not support that transport, and the
  conversation says so. **Auto-approve tools** has no effect: the agent's own
  configuration says when it asks. In a project whose tasks run in the
  sandbox, a custom agent gets no MCP servers.
- **Questions.** The protocol carries permission requests only. An agent that
  wants to ask something else has to write it in its reply.

When herdr does not understand the kind, the start fails with herdr's error
and the task records a normal failed start. Custom kinds that run in a
terminal app load API connections only, not MCP servers; see
[Connections](/docs/user/concepts/connections.md) and
[Runtime](/docs/user/concepts/runtime.md#custom-agents).
