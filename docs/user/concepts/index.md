# Concepts

Delta Agent has a small vocabulary. Everything else follows from these
pieces:

- [Agent mode](/docs/user/concepts/agent-mode.md) holds private
  conversations that need no repository; Work holds everything below.
  Agent's recommendations reach a project only when you file them into its
  triage, and nothing filed starts on its own.
- A [project](/docs/user/concepts/projects.md) is a working directory and
  the tenant for work. An unfiled task belongs to no project.
- An [issue](/docs/user/concepts/issues.md) is a unit of work kept from
  triage through done. A [task](/docs/user/concepts/tasks.md) is one agent
  attempt at work, usually linked to an issue or created directly.
- A **run** is one agent session inside a task. Retry, resume and follow-ups
  can create more than one run for the same task. A task's conversation,
  changes, timeline, checks and cost belong to the task; its terminal lives
  in a run.
- A settled turn becomes `review`. Review is not done: only a person can
  mark a task `done`, with five recorded exceptions:
  [automation tasks](/docs/user/concepts/automations.md#automation-tasks-close-themselves),
  tasks that [an agent on Autopilot](/docs/user/concepts/agent-mode.md#let-an-agent-finish-its-own-tasks)
  started and may finish itself,
  [questions about the code](/docs/user/concepts/agent-mode.md#ask-about-the-code),
  which only read, and, where you switch it on,
  [tasks whose request you merged](/docs/user/guides/worktrees-and-merging.md#mark-tasks-done-after-their-merge)
  and tasks that [an agent started and judges done](/docs/user/concepts/agent-mode.md#let-an-agent-close-tasks-it-judges-done).
- [Permissions](/docs/user/concepts/permissions.md) set what an agent may do
  before asking you. Approval rules can answer known-safe approvals in a
  project.
- [Usage limits](/docs/user/concepts/usage-limits.md) read plan usage and
  hold queued work that would exhaust an account, and Billing reports spend.
- [Agent mode](/docs/user/concepts/agent-mode.md) holds your agents: you talk
  to one, and it can file issues and start tasks. The named agents Work had
  are [archived](/docs/user/concepts/agents.md#archived-agents).
- A task can delegate work to
  [subtasks](/docs/user/concepts/agents.md#subtasks).
- The [library](/docs/user/concepts/library.md) holds skills, memories,
  rubrics, checks and learning proposals. A task's context is composed from
  the library once and then stays fixed.
- [Automations](/docs/user/concepts/automations.md) run work on a schedule
  or through an inbound trigger, without a person watching.
- [Connections and secrets](/docs/user/concepts/connections.md) supply MCP
  servers, API credentials and shared or personal secrets to tasks.
  [Sign-ins](/docs/user/concepts/sign-ins.md) explains where agent CLI
  logins live and which ones Delta Agent can hold for you.
- [Artifacts](/docs/user/concepts/artifacts.md) are project-scoped pages,
  documents, decks, boards and images published by agents or created by you.
- [Changes and review](/docs/user/concepts/changes-and-review.md) covers
  diffs, review comments, pull requests and project checks.
  [Bake-offs](/docs/user/concepts/bake-offs.md) send one brief to several
  agent configurations and compare the results.
- [Notifications](/docs/user/concepts/notifications.md) deliver status
  changes to the desktop, browser, phone or webhooks.
- [Modules](/docs/user/concepts/modules.md) switch optional features off to
  keep the rail and dialogs short.
- [Accounts](/docs/user/concepts/accounts.md) add per-person sign-ins,
  roles and project membership when more than one person shares a server.
- [Runtime](/docs/user/concepts/runtime.md) explains where terminals run,
  how agent CLI versions are checked, and how to add custom agents.
- [Safety](/docs/user/concepts/safety.md) and
  [Privacy](/docs/privacy.md) describe the security model,
  offline mode and what leaves the machine.
