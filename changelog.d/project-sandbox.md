### Added

- **A sandbox per project (still being built).** An admin can switch on **Run new
  tasks in Delta Agent's sandbox** in the project's settings. Each new task then
  starts in a container with its own list of what it may reach, and the task page
  shows that list. In Read only, the workspace cannot be changed, the agent
  reaches only its model, and its token only reads Delta Agent. Rules that are not
  enforced yet, such as commits on the task's own branch only, are marked. A
  task has a home folder of its own, without other agents' sign-ins or what
  another task left behind. Codex and Antigravity CLI need one sign-in for it:
  `delta-agent container login codex --sandbox`. Claude Code needs a sign-in
  Delta Agent holds, and OpenCode a provider key it holds; without one they keep
  the home that tasks share. An admin can also let a project bring your own
  agent instructions and skills, read-only. The
  switch is off by default and needs `[container]` and up-to-date runners. See
  [Permissions](docs/user/concepts/permissions.md#the-sandbox-of-a-project).
