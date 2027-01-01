### Added

- **A sandbox per project (still being built).** An admin can switch on **Run new
  tasks in Delta Agent's sandbox** in the project's settings. Each new task then
  starts in a container with its own list of what it may reach, and the task page
  shows that list. In Read only, the workspace cannot be changed, the agent
  reaches only its model, and its token only reads Delta Agent. Full auto reaches
  public hosts, and a private address only when it is listed. Rules that are not
  enforced yet, such as commits on the task's own branch only, are marked. The
  switch is off by default and needs `[container]` and up-to-date runners. See
  [Permissions](docs/user/concepts/permissions.md#the-sandbox-of-a-project).
- **Hosts and limits per project and per task.** In the sandbox, a project has its
  own hosts, memory and processor limits on top of the server's, and **More
  options** in the new-task form changes them for one task. A change counts for
  the next run, without a restart. An agent can only give its tasks less than it
  has. For tools that cannot work through a proxy, a project can choose a direct
  network, which has no control per host. New options under `[container]`:
  `max_cpus` and `max_memory`, the most a project or task can ask for, and
  `model_addresses`, for an agent that uses a model on another address.
