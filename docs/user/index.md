# Delta Agent documentation

Delta Agent is a local workspace for teams that work with AI agents. It runs
Claude Code, Codex, OpenCode and Antigravity CLI in real terminals, gives
every task a durable brief, conversation and history, and puts approvals,
changes and review in one browser panel on your own machine.

Agent mode is for questions, brainstorms, file analysis and reports in
private threads, without choosing a repository; what it recommends goes into
a project's triage only when you file it. See
[Agent mode and Work mode](/docs/user/concepts/agent-mode.md).

You do not hand-edit configuration to get started: a setup wizard checks the
runtime and agent CLIs, creates a project, and walks your first task through
running, answering a dialog, review and done.

## Who these docs are for

- **New users**: follow [Install](/docs/user/getting-started/install.md) and
  [Your first task](/docs/user/getting-started/first-task.md). You can also
  [try the sample project or demo](/docs/user/getting-started/sample-and-demo.md)
  before pointing an agent at your own repository.
- **Everyday use**: the [Concepts](/docs/user/concepts/index.md) section
  explains Agent and Work modes, tasks, runs, review, projects, named
  agents, the library, automations, connections and accounts.
- **Specific workflows**: the Guides cover worktrees and merging, schedules
  and triggers, external trackers, remote access, hardening and operations.
- **Reference**: configuration, the command line, the HTTP API, agent output
  blocks, privacy, compatibility and the glossary are kept alongside the
  guides.
- **When something is wrong**: [Troubleshooting](/docs/user/troubleshooting.md)
  names the fix for missing runtimes, signed-out CLIs, unrecognised dialogs,
  a paused queue and locked secrets, and lists the known limits.

These docs are built from the same release as the binary, ship offline in the
release archive, and are versioned with each release.
