# Hardening and isolation

Nothing beyond the default install is required to run Delta Agent for one
person on one machine. This guide helps you choose the optional layers when
agents read repositories or content you do not control, or run unattended.

## What the default protects

Out of the box:

- The server listens on `127.0.0.1:8789` and requires a sign-in by default.
  The first start creates an operator token, stores only its SHA-256 in
  `config.toml`, and prints a one-time sign-in link. Cross-origin writes and
  unknown `Host` headers are refused.
- Agents run in real terminals held by the built-in terminal host (or herdr),
  which outlive server restarts. Every task gets its own run token scoped to
  its project.
- Secret and connection values are write-only and masked wherever Delta Agent
  stores or sends text. With `token_sha256`, the secrets key file is stored
  locked with the operator token.
- Tasks run as your operating-system user, in the project folder or an
  isolated git worktree. Agents can do anything that user can do.

The last point is the main boundary to strengthen. Use
`delta-agent doctor` or **Settings → Health** to see what an agent running
as your user could currently reach. Warnings about `docker`, `sudo`, WSL
interop or writable Windows drives are informative until you enable one of
the isolation layers below.

## At a glance

| Layer | Protects against | Needs | Guide |
| --- | --- | --- | --- |
| The sandbox of a project | A task reaching your files, other tasks, other agents' sign-ins, or hosts you did not list | Docker or Podman, or bubblewrap on Linux; an admin moves the project | [Permissions](/docs/user/concepts/permissions.md#the-sandbox-of-a-project) |
| Separate OS user | Agents reading your files, credentials, ssh keys and Delta Agent's database | Linux, sudo, systemd | [Agent user](/docs/user/guides/agent-user.md) |
| Containers | Agents reaching your home directory or Delta Agent's state; also bounds task resources | Docker or Podman; Linux or macOS | [Container isolation](/docs/user/guides/container-isolation.md) |
| [The sandbox of a project](/docs/user/concepts/permissions.md#the-sandbox-of-a-project) (still being built) | A task reaching your files, other tasks, or hosts and secrets nobody listed | Containers, or bubblewrap on Linux | [Permissions](/docs/user/concepts/permissions.md#the-sandbox-of-a-project) |
| Remote access hardening | Strangers on the network reaching your API | A public URL, HTTPS, strong sign-in | [Remote access](/docs/guides/remote.md) |
| Secrets key | Stored credentials being read off disk by an agent or other local process | `token_sha256` (default) or admin passwords/passkeys | [Secrets key](/docs/user/guides/secrets-key.md) |
| Checks and commands | A command a task wrote running with your rights | Agent user or containers on | [Changes and review](/docs/user/concepts/changes-and-review.md#project-checks) |

`[agent_user]` and `[container]` are alternatives: choose the one that fits
your machine. Enabling containers lets tasks and project checks run in a
sandboxed home with only the workspace, the repository's git folder and the
task's own container home visible. Enabling an agent user gives agents and
checks a separate account with no route to root and no access to your
credentials. Neither is required for a local personal install. The sandbox of a
project uses containers when they are on, and bubblewrap when both are off. With
`[agent_user]` on, the sandbox cannot start on this machine, so that account is for
projects on the host.

## A practical hardening path

1. **Keep sign-in on.** Check that `config.toml` has no `auth = "off"` and
   that `[server] token_sha256` is set. If you have stored secrets and user
   accounts, read [Secrets key](/docs/user/guides/secrets-key.md) before
   changing auth settings.
2. **Isolate agents.** If you handle untrusted repositories or run
   automations, enable either [containers](/docs/user/guides/container-isolation.md)
   or an [agent user](/docs/user/guides/agent-user.md). Check the result with
   `delta-agent doctor`: its isolation probe expects your home files, ssh
   keys, Delta Agent's database and secrets key, and container-engine sockets
   to be out of reach.
   Then decide per project:
   [sandbox or host](/docs/user/concepts/permissions.md#sandbox-or-host). In the
   sandbox Delta Agent limits what each task reaches; on the host only the agent
   user, the container and each agent CLI's own flags do.
3. **Isolate checks and commands.** With containers or the agent user on,
   project checks run as the agent user or in a container instead of as you.
   Set `[task_scope] enabled = true` (the default on Linux) so each run's
   process tree is placed in its own scope and anything a task leaves running
   is cleaned up when the run ends.
4. **Limit what a task can reach.** Service the API only on loopback or behind
   HTTPS. If other devices must reach it, follow
   [Remote access](/docs/guides/remote.md), set
   `[server] public_url`, and consider
   [user accounts and roles](/docs/user/concepts/accounts.md) instead of
   sharing the operator token. Prefer a VPN/Tailscale or a reverse proxy for
   smaller exposures.
5. **Keep the secrets key locked.** Prefer `[server] token_sha256` over a
   plaintext `[server] token`. With user accounts and no `token_sha256`, admins'
   passwords and passkeys lock the key; read
   [Secrets key](/docs/user/guides/secrets-key.md) for lockout recovery.
6. **Operate it like a server.** Run the login service, take backups to a
   separate disk, read upgrade notes before upgrading, and keep runners on the
   same version as the server. See
   [Operations](/docs/user/guides/operations.md) and
   [Remote runners](/docs/user/guides/remote-runners.md).
7. **Turn off outbound features you do not want.** No telemetry is collected.
   `[network] offline = true` or **Settings → Server → Offline mode** stops
   outbound integrations. [Privacy](/docs/privacy.md) lists
   every destination and what leaves the machine.

## What Delta Agent never does

- It never stops the herdr server or the built-in host on its own when doing
  so would end an agent that has a workspace.
- It never lets an agent raise its own permission mode, change rules, approve
  its own dialogs or bypass a human gate (`403 human_gate`).
- It never lets an agent change [protected branches](/docs/user/concepts/agent-mode.md#change-protected-branches)
  or [what agents may do without asking](/docs/user/concepts/agent-mode.md#change-what-agents-may-do-without-asking),
  or [delete a task, issue or project](/docs/user/concepts/agent-mode.md#delete-from-a-thread), without you. Accepting takes a signed-in session; an API token is refused
  (`403 session_required`). With sign-in off the server cannot tell you from
  another program on the machine, and a program that can read the operator token
  can sign in with it. Turn sign-in on, and run agents
  [in a container](/docs/user/guides/container-isolation.md) or as another user, to rule
  that out.
- It never gives an agent in a chat the value of a secret or connection. An agent can
  [propose one](/docs/user/concepts/agent-mode.md#add-a-secret-or-connection); an
  admin who is signed in types the value on the card, and it goes to the encrypted
  store only. Check the command or address on that card: tasks run it, or send data
  to it.
- It never marks a task done automatically except for
  [automation tasks](/docs/user/concepts/automations.md#automation-tasks-close-themselves)
  under their narrowed rules, and a task that an agent someone set to
  **Autopilot** [started and finishes](/docs/user/concepts/agent-mode.md#let-an-agent-finish-its-own-tasks)
  when every check passed on exactly the commit it merges. Protect the branches
  no agent may merge into in **Project settings → Protected branches**: the list
  starts empty. A [question about the code](/docs/user/concepts/agent-mode.md#ask-about-the-code)
  that an agent asked closes too, once it answered in Read only and the code is
  as it was. An agent whose owner switched on **May close tasks it judges done**
  (off by default) also [closes tasks it started](/docs/user/concepts/agent-mode.md#let-an-agent-close-tasks-it-judges-done)
  when their work is merged and nothing is open. That rests on its own judgement,
  which text in a task's result can mislead; it merges nothing and you can reopen
  the task. **May close issues it judges done** (off by default, apart from the
  other) [does the same for issues](/docs/user/concepts/agent-mode.md#let-an-agent-close-issues-it-judges-done).
  Work that waited for such an issue can then start, and the issue closes in a
  connected tracker too.
- An agent in Agent mode pushes a task's branch to your Git host only after you accept a
  card, or by itself once its owner switched on **May push branches of its tasks** (off by
  default). It then [pushes and opens a request](/docs/user/concepts/agent-mode.md#let-an-agent-push-a-branch)
  with a title and description of its own, also after it read what a task answered.
  Misleading text there can bring unwanted code or text onto the Git host before anybody
  reviewed it. Everyone who can read the repository sees that, and a push cannot be taken
  back. Known secrets are masked in the title and description, not in the commits. It
  never forces, merges or pushes to a protected branch.
- An agent in Agent mode changes the main checkout of a project only after you accept a
  card, or pulls it by itself once its owner switched on **May pull the main checkout** (off
  by default). A pull [only moves the branch forward](/docs/user/concepts/agent-mode.md#let-an-agent-update-your-local-branch)
  to what is on your Git host. Switching the branch and removing merged branches always
  need a card.
- It never exposes artifacts unsandboxed: artifact pages run in a sandboxed
  iframe with a restrictive Content Security Policy.

For the full security model, including what an agent can read when it runs
as you, see [Safety](/docs/user/concepts/safety.md). For the exact commands
to verify each layer, run `delta-agent doctor` and open **Settings → Health**.
