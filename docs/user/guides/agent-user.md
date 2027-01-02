# Agent user

## Enabling the agent user

Nothing here is required. Out of the box every agent runs as you, which is
how most setups work and needs no extra steps. `delta-agent doctor` then warns
about what an agent could reach as you (the `docker` group, `sudo`, WSL
interop, a writable Windows drive); those warnings are information, not
errors.

Turn the hardening on when agents read content you do not control (third-party
repositories, web pages, issues from others) or run unattended from schedules
and webhooks. Agents, and the project's checks, then run as a dedicated account
with no route to root and no access to your credentials or Delta Agent's state. The cost: that account has
its own CLI logins, and it has none of your git/SSH/cloud credentials, docker or
Windows tools unless you hand them over on purpose.

**It is for projects on the host.** Bubblewrap does not work with the agent user, so
with it on no project can use
[the sandbox](/docs/user/concepts/permissions.md#sandbox-or-host) on this machine.
For that, use [`[container]`](/docs/user/guides/container-isolation.md) instead of
`[agent_user]`. A project that is in the sandbox already fails to start its tasks; it
never runs them on the host instead. Delta Agent says this where you choose, and
`delta-agent doctor` says it too.

To enable it (once; Linux only):

```bash
delta-agent agent-user setup --dry-run   # optional: print what it would change, change nothing
delta-agent agent-user setup             # account, sudo rule, home view, WSL guard
delta-agent agent-user login             # sign Claude Code in as it (after the next step)
sudo -u delta-agent-runner -i            # sign codex/opencode/agy in: run each once
```

Run it as yourself, without `sudo` in front: it asks for your password through
sudo where it needs root.

Then turn it on in `~/.config/delta-agent/config.toml`:

```bash
delta-agent config set agent_user.name=delta-agent-runner
```

On WSL run `wsl.exe --shutdown` from Windows so the Windows drives remount as
yours only (this ends every WSL process, agents included). Restart Delta Agent
(`delta-agent service restart`, or however you run it) and check `delta-agent doctor`: the agent user, its sudo
rule (`!use_pty`), the home view and agent isolation should all print `OK`.

To turn it off again, run `delta-agent config unset agent_user.name` and restart; agents
run as you again. What the setup changes and how a run works is under
[Agent user](/docs/user/guides/agent-user.md#agent-user).

## Agent user

By default agents run as the user running Delta Agent. If that user is in
`docker` or `sudo`, or on WSL can use interop, an agent can become root and
read anything, including the open secrets key. `[agent_user]` runs every task
agent as a dedicated account instead:

```bash
delta-agent agent-user setup     # add --disable-interop to turn WSL interop off for everyone
sudo -u delta-agent-runner -i    # install and sign in to claude / codex / opencode / agy as it
```

```toml
[agent_user]
name = "delta-agent-runner"
# home_view = ""   # default: <data dir>/agent-home
```

The setup (idempotent, `--dry-run` prints what it would do) creates the
account outside `docker` and `sudo`, adds a sudoers rule that lets only you
start processes as it (`NOPASSWD:SETENV`, nothing for the account itself)
and keeps those processes on the pane's own terminal (`!use_pty`: with sudo's
default `use_pty` herdr would see only `sudo` and never detect the agent),
mounts a bindfs view of its home at `home_view` so the server can read the
agent's own transcripts, and on WSL keeps it away from the interop sockets
and Docker Desktop's sockets (a guard timer narrows `/run/WSL` and the shared
socket folders to your group) and makes the Windows drives yours only
(`umask=077` in `/etc/wsl.conf`, applied after `wsl.exe --shutdown`).

To undo it, run `delta-agent config unset agent_user.name`, stop Delta Agent, then run
`delta-agent agent-user remove` (add `--agent` or `--view` when they were not
the defaults). It stops and removes the units, unmounts the
home view, removes the sudo rule and deletes the account with its home; WSL
still needs the `/etc/wsl.conf` lines removed by hand.

At every start the task's wrapper runs the agent through
`sudo -n -u <agent> -H` and the agent's own login shell, with the run's
environment passed by name. With a task scope it also starts the scope's OOM
rank keeper through `sudo -n -u <agent> -- /bin/sh -s` (a second sudo log
line per start): only the account itself can raise its processes'
`oom_score_adj`, and the keeper keeps the agent ranked below its own children
so an OOM inside the task takes a child, not the agent (OpenCode's own
`opencode serve` counts as the agent). Before all that,
Delta Agent grants the account read/write POSIX ACLs on the workspace and the
repository's git folder (default ACLs keep files either side creates usable
by the other) and traverse-only
`--x` on the folders above them. A tool that creates a folder with mode 0755
still leaves it read-only to you through the ACL mask, so before removing a
worktree Delta Agent has the agent account give your user `rwx` on every folder
it owns there. Nothing else of yours is granted. A start
that cannot do any of this fails with the reason; it never falls back to
running the agent as you. A project whose folder contains Delta Agent's data
directory, database or secrets key (a project rooted at your home, say) cannot
start agents as the agent user: the grant would give it those too. The server
also keeps its data directory, database, log and secrets key readable only by
its own user.

The account can write the repository's `.git/config` and `.git/hooks`, so Git
that Delta Agent runs there works with a checked copy of the configuration:

- A new setting that names a program stops it with an error. So does one from
  before the task that names a file the account can change, such as a filter
  script in the repository.
- None of the repository's hooks run, nor hooks set in your own Git
  configuration. Git LFS's hooks do. What a hook guards, such as tests before a
  push, belongs in a project check, which runs as the account (see below).
- It does not push to a repository in a folder that the account can write.

The Git you run yourself has no such copy. Delta Agent looks every 20 seconds and
warns on the task when the configuration got a setting that may run a program, or
when the folder's `.git` no longer leads to its own repository. To look at the
settings, use `git --no-pager config --local --list`: without `--no-pager`, Git
starts the pager that the same file can name.

A program you configured yourself still runs as you, so do not point a Git
filter at a tool that loads scripts from the repository. See [A folder's Git repository was changed](/docs/user/troubleshooting.md#a-folders-git-repository-was-changed).

**Project checks run as the agent user too.** A check such as `make test` or
`npm test` runs a Makefile or `package.json` script the agent could just have
written, and checks start on their own when a turn settles into review; run as
you, that would be the agent's code running with your rights, with no one
asking. With `[agent_user]` set, each check gets the same grant as a run on
its folder and the git folder, then runs as
`sudo -n -u <agent> -H -- /bin/sh -lc 'cd <folder> && exec /bin/sh -c <command>'`:
the account's own login shell, `$HOME` and `PATH`, so the check's tools must
be installed for that account as the agent's are. sudo gets only the terminal
and locale variables and `PATH` from the server, so `DELTA_AGENT_TOKEN`, the
run's connection values and your own variables never reach the check, and it
starts in a session of its own, without the terminal the server may have
been started from. A probe
through the same sudo line runs first: a check that cannot start as the
account (no sudo rule, the account missing, a folder it cannot enter) fails
with sudo's or the shell's message and never runs as you instead. Your user
cannot signal the account's processes, so a timeout or a cancel runs `kill`
as the account through the same rule (a few more sudo log lines per stop): on
the check's process group and the group of every process below it (a browser
a test started with `setsid` too), SIGTERM first and SIGKILL 3 s later; leftovers in the group are killed the same way after a normal exit. With
task scopes on the check runs in a [scope](/docs/user/concepts/changes-and-review.md#project-checks) whose
`cgroup.kill` does the SIGKILL and the cleanup after an exit instead: it
reaches every one of the account's processes in the scope without sudo, and
the account cannot move a process out of it. A
check that still does not end is reported as possibly still running instead
of holding the queue. A folder an earlier check created as you with mode 0755
stays read-only to the account (the ACL mask); remove it once if a check
fails writing there.

Without `[agent_user]` an agent can open `delta-agent.db` itself and change rows
(mark a task done, accept a triage issue, edit a setting) without the API's
human gates. The server cannot block a process running as you, but it notices:
every 10 seconds it checks whether another process committed to the
database, logs a warning, and shows a red banner on the dashboard with how
often and when. Delta Agent's own `doctor --fix-usage` and `secrets scrub` count
too. Reading the database with `sqlite3` is not reported.

The agent user signs in with its own CLI accounts. An added Claude account uses
that sign-in too, until you sign it in there itself with
`delta-agent agent-user login --account <name>`, or store an API key for it,
which reaches the agent user through sudo's keep list
([Signing Claude Code in](/docs/user/concepts/sign-ins.md#signing-claude-code-in)). `delta-agent doctor` probes the account as
itself and warns when it can become root (a root-capable group, passwordless
sudo, a docker or Docker Desktop socket, WSL interop, a writable Windows drive)
or read your state. Without `[agent_user]` it runs the same probe on your own
user.
