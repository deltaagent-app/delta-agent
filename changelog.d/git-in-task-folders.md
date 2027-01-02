### Security

- **Git in a task's folder.** Git that Delta Agent runs in a task's folder, on
  this machine or a runner, keeps to the repository the task started with. When
  the folder's `.git` leads somewhere else, Delta Agent says so and runs nothing.
- **Containers and the agent user.** In a container, `.git` itself can no longer
  be moved or replaced. With a container or a separate agent user, Delta Agent's
  Git uses only settings that run nothing or were there before the agent, also
  when the repository's configuration changes while the agent or Git is running.
- **Links in a Git folder.** With a container or a separate agent user, an agent
  could put a symbolic link in the Git folder and have Delta Agent's Git write to
  one of your files. That Git can now change files only in the repository and the
  task's folder. This needs Linux 5.19 or later; on macOS and older kernels Delta
  Agent looks for such links before each Git command instead.
- **Files Delta Agent puts in a task's folder.** Guides, skills, images and
  artifacts go to `.delta-agent-artifacts/` there. Delta Agent, here and on a
  runner, now makes sure that they stay in that folder. Update your runners too.
- **Your own Git beside a container.** A task now warns when its container can
  write `.git/config` because Git on your machine replaced the file, and when the
  repository's configuration got a setting that may run a program. Delta Agent
  itself no longer replaces the file when it deletes a branch. See
  [Git on your machine](docs/user/guides/container-isolation.md#git-on-your-machine).

### Changed

- **Submodules.** A submodule on another commit still shows as a change.
  Uncommitted files inside a submodule no longer do, and a checkout with a
  submodule in it does not count as clean for a merge on Autopilot.

### Upgrade notes

- **With a container or the agent user** no hook runs when Delta Agent commits,
  merges or pushes, except Git LFS's. They still run for you and for the agent.
  Move what a hook guards to a project check.
- **Git filters with a container or the agent user.** A filter or other program
  that `.git/config` names must lie outside the repository and the tasks'
  folders, or Delta Agent's Git stops with a message. It also stops when you add
  one after a task has started there, until you confirm it: see
  [Troubleshooting](docs/user/troubleshooting.md#a-folders-git-repository-was-changed).
- **What such a filter writes.** With a container or the agent user it can write
  only in the repository, the task's folder and `$TMPDIR`: see
  [Troubleshooting](docs/user/troubleshooting.md#a-folders-git-repository-was-changed).
- **Changing a repository yourself.** After `git init`, `git worktree move` or a
  similar change in a task's folder, Delta Agent may ask you to confirm it: see
  [Troubleshooting](docs/user/troubleshooting.md#a-folders-git-repository-was-changed).
- **Containers that are running during the upgrade** keep their old mounts until
  their task's next run.
