### Added

- **A sandbox per project (still being built).** An admin can switch on **Run new
  tasks in Delta Agent's sandbox** in the project's settings. Each new task then
  starts in a container with its own list of what it may reach, and the task page
  shows that list. In Read only, the workspace cannot be changed, the agent
  reaches only its model, and its token only reads Delta Agent. In the other modes
  the agent commits on the task's own branch and can change nothing else in the
  repository; Delta Agent brings its commits in after each turn and keeps a
  rewritten commit apart until you choose. Rules that are not enforced yet, such as
  who may push, are marked. The
  switch is off by default and needs `[container]` and up-to-date runners. See
  [Permissions](docs/user/concepts/permissions.md#the-sandbox-of-a-project).
