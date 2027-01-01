### Added

- **A sandbox per project (still being built).** An admin can switch on **Run new
  tasks in Delta Agent's sandbox** in the project's settings. Each new task then
  starts with its own list of what it may reach, and the task page shows that
  list. A container carries the list out or, on Linux without `[container]`,
  bubblewrap with the agent CLIs and tools already installed; folders with more
  tools go in `[sandbox] tool_folders`. `delta-agent doctor` says whether
  bubblewrap works, and a sandbox that cannot start fails the task. In Read only,
  the workspace cannot be changed, the agent reaches only its model, and its token
  only reads Delta Agent. In the other modes the agent commits on the task's own
  branch and can change nothing else in the repository; Delta Agent brings its
  commits in after each turn and keeps a rewritten commit apart until you choose.
  Rules that are not enforced yet, such as who may push, are marked. The switch is
  off by default; on a runner it needs `[container]` and an up-to-date runner. See
  [Permissions](docs/user/concepts/permissions.md#the-sandbox-of-a-project).
