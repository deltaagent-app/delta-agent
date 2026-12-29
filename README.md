# Delta Agent

A local workspace for teams that work with AI agents. Developers run Claude
Code, Codex, OpenCode and Antigravity CLI in real terminals, with durable
tasks, review, changes and approvals. Colleagues who never open a repository
use the same browser panel to research, analyse files, write reports and hand
work over.

Delta Agent is for developers first, and then for small and mid-sized teams in
which one technical person installs and runs it for everyone else. It is made
in the EU and runs on your own machine or server. That does not keep all data
in the EU: the agents send prompts, and the files they read, to the model
provider you choose, and many of those are in the US.
[Privacy](docs/privacy.md) says what goes where.

> [!WARNING]
> **This is an alpha.** Expect bugs, missing pieces and changes that break your
> setup between versions. It runs coding agents that execute commands on your
> machine, so try it on a project you can restore, keep backups, and do not
> rely on it for important work yet. It comes without any warranty
> ([EUPL-1.2](LICENSE)). It is in daily use on Linux; on macOS only the
> automated tests have run, and WSL 2 is untested.
> [Tell us what breaks](https://github.com/deltaagent-app/delta-agent/issues).

**[Try the demo in your browser](https://demo.deltaagent.app/)**: nothing to
install, no account. The documentation is on
[deltaagent.app](https://deltaagent.app/).

![Delta Agent's demo board showing tasks, a waiting approval, changed files and an artifact](docs/user/assets/demo.png)

*The built-in demo runs in your browser on made-up projects: the board, an
approval, a diff review, branches, an artifact, issues and automations. No
agent or repository is touched.*

## What it is

- **Durable tasks.** Brief an agent once; the task keeps its conversation,
  worktree, changes, checks, timeline and runs across restarts. A settled turn
  moves to `review`; only you mark a task `done`, unless you set an agent of
  Agent chat to Autopilot: it can finish a task it started once every check
  passed on exactly the commit it merges. A question about the code, which only
  reads, closes itself too, and a project can mark a task done after you merge
  its request on GitHub or GitLab. You can also let an agent close the tasks it
  started once it judges them done and their work is merged, and, with a switch of
  its own, their issues. Pick one model version, or a
  family that always starts on its newest.
- **Agent chat.** Ask, brainstorm, analyse a file or draft a report in private
  threads, without a project or checkout (on
  [supported Linux hosts](docs/runtime-model.md#private-agent-turns)). Turn a
  reply into issues, a [report](docs/contracts/api.md#reports-from-a-thread) or
  a [scheduled question](docs/contracts/api.md#schedules-in-a-thread). Make
  [agents of your own](docs/user/concepts/agent-mode.md#your-agents) that
  [plan issues](docs/user/concepts/agent-mode.md#what-an-agent-may-do-in-work)
  and [start and steer tasks](docs/user/concepts/agent-mode.md#start-and-steer-tasks-from-a-thread)
  in the projects you link; you set per agent whether it asks first, and
  [some changes always do](docs/user/concepts/agent-mode.md#what-waits-for-you-and-what-stays-yours). Web
  research and [dictation](docs/user/guides/voice.md) are off until you turn
  them on.
- **Real terminals.** Agents run in Delta Agent's built-in terminal host (Linux
  and macOS) or in [herdr](https://herdr.dev). Conversations come from each
  CLI's native transcript, and the terminal drawer is always one click away.
- **Review built in.** See diffs, leave review comments, run project checks and
  rubrics, merge task branches or open a pull request or merge request.
- **More than one task.** Agents of your own that file issues and start tasks,
  a library of skills and memories, subtasks, issues and backlog, bake-offs, artifacts,
  schedules and inbound triggers, notifications, and remote runners.
- **Local by default.** One Go binary, SQLite and a browser UI bound to
  `127.0.0.1`, with sign-in on and secrets sealed. Optional hardening adds a
  separate agent user, containers, a secrets key and remote access.

## Install

```bash
curl -fsSL https://github.com/deltaagent-app/delta-agent/releases/download/v0.1.0-alpha.1/install.sh | sh -s -- --version 0.1.0-alpha.1
```

There is no stable release yet, so the command names the alpha.

The installer
picks the build for your Linux or macOS machine (amd64 or arm64), checks it
against the release's `SHA256SUMS` — and that file's
[Sigstore](https://www.sigstore.dev) signature when `cosign` is installed — and
puts `delta-agent` in `~/.local/bin`. `--version` picks the version. Once
installed this way, `delta-agent update --version <version>` moves to another
alpha; from the first stable release on, `delta-agent update` finds the newest
one by itself. The server's own opt-in release
check is off by default (see
[Upgrades and downgrades](docs/user/guides/operations.md#upgrades-and-downgrades)).

You need:

- Linux or macOS (on Windows, run inside WSL 2 — see
  [Install](docs/user/getting-started/install.md#windows-run-inside-wsl-2))
- git 2.39+
- at least one of `claude`, `codex`, `opencode` or `agy` on `PATH`, signed in
  ([herdr](https://herdr.dev) 0.9.0+ is optional; the built-in terminal host
  needs nothing else)

Other ways to install — a release archive, the container image, building from
source, or Homebrew once there is a stable release — are in [Install](docs/user/getting-started/install.md).

## Your first task

```bash
delta-agent doctor     # checks git, the agent CLIs and the runtime, and names any fix
delta-agent            # serves http://127.0.0.1:8789
```

1. Open <http://127.0.0.1:8789> and follow the one-time sign-in link the first
   start printed; keep the operator token in a password manager.
2. With no project, you start in **Agent** and can ask or brainstorm. Choose
   **Work** for the setup wizard. It checks the CLIs and runtime, then creates a project
   — a folder, a repository URL it clones, or a throwaway sample project.
3. Brief a task, watch it run, answer any approval or question from the task
   bar, review the changes and checks, then merge and **Mark done**.

The full walkthrough, including what to do at every stage, is
[Your first project and first task](docs/user/getting-started/first-task.md).
You can also [try the sample project or built-in demo](docs/user/getting-started/sample-and-demo.md)
without pointing an agent at your own code.

## Documentation

The user documentation lives under [`docs/user/`](docs/user/index.md), with a
generated [configuration reference](docs/configuration.md), and builds into a
static, fully offline site:

```bash
make docs     # writes docs/site-dist/index.html (search, dark/light, no network)
```

Every release ships the same site as `delta-agent-docs_<version>_static.tar.gz`
beside the binaries, in `SHA256SUMS`.

| Read | For |
| --- | --- |
| [Getting started](docs/user/index.md) | Install, quickstart, first project and task, sample project and demo |
| [Concepts](docs/user/concepts/index.md) | Tasks vs runs, review vs done, projects, agents, library, automations, connections, sign-ins, accounts and safety |
| [Guides](docs/user/guides/worktrees-and-merging.md) | Worktrees and merging, schedules and triggers, trackers, remote access, hardening, agent user, containers, secrets key, operations and remote runners |
| [Reference](docs/configuration.md) | Configuration, command line, HTTP API, agent output protocols, privacy, compatibility |
| [Troubleshooting](docs/user/troubleshooting.md) | Missing or old herdr, signed-out CLIs, unrecognised dialogs, stale host, stuck queue, sign-in and secrets recovery, known limits |
| [Glossary](docs/glossary.md) | One meaning for every word the panel uses, also shown in the app's Help |
| [Development](docs/development.md) | Build, test, release and architecture docs for contributors |
| [Changelog](CHANGELOG.md) | What each release changes and migrates |

The HTTP API's hand-written contract is
[docs/contracts/api.md](docs/contracts/api.md); its checked-in OpenAPI 3.1
contract is served at `/api/openapi.json`, with a browsable reference at
`/api/docs`.

## License

Copyright 2026 Delta Agent contributors.

Licensed under the EUPL, version 1.2 (`EUPL-1.2`). The [LICENSE](LICENSE) file
has the full text, and the European Commission publishes it in the
[other EU languages](https://interoperable-europe.ec.europa.eu/collection/eupl/eupl-text-eupl-12).
The license applies worldwide. If you distribute a modified version, or offer
it to others as an online service, you must make its source available too.

Bundled third-party software and fonts keep their own licenses, listed in
`THIRD-PARTY-NOTICES.txt` in each release archive and under Settings → About.
The agent CLIs, including those in the container image, have their own terms.
