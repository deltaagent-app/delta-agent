### Added

- **Sandbox or host, per project.** Whoever creates a project now chooses where its
  tasks run: in Delta Agent's sandbox or directly on the host. Nothing is chosen
  beforehand, and no project is made without an answer: not in New project, the setup
  wizard, a clone, the sample project or the API (`runs_in`). For a project an agent
  proposes, you choose when you accept it, so an agent on Autopilot no longer creates
  one by itself. Where the sandbox cannot start, the form says why and how to solve
  it. An admin can change it at any time; no agent can. Projects you have stay on the
  host, with their modes, schedules and triggers as they are. See
  [Permissions](docs/user/concepts/permissions.md#sandbox-or-host).
- **What the sandbox does.** Each new task there starts with its own list of what it
  may reach, and the task page shows that
  list. A container carries the list out or, on Linux without `[container]`,
  bubblewrap with the agent CLIs and tools already installed; folders with more
  tools go in `[sandbox] tool_folders`. `delta-agent doctor` says whether
  bubblewrap works, and on Ubuntu 24.04 shows the command that allows it. It does not
  work with `[agent_user]`, which is for projects on the host; `[container]` is its
  alternative. A
  sandbox that cannot start fails the task. In Read only,
  the workspace cannot be changed, the agent reaches only its model, and its token
  only reads Delta Agent. Full auto reaches public hosts, and a private address
  only when it is listed. In the other modes the agent commits on the task's own
  branch and can change nothing else in the repository; Delta Agent brings its
  commits in after each turn and keeps a rewritten commit apart. On the task page
  you compare it with the branch and then use it or drop it. The agent cannot
  change a submodule, and a partial clone is refused with the command that makes it
  a full one. An agent that started subtasks can diff and merge their branches by
  name; on a runner that needs this version. A rule that cannot be enforced, such
  as the push rule of a task with an API connection, is marked. On a runner the
  sandbox needs `[container]` and an up-to-date runner. See
  [Permissions](docs/user/concepts/permissions.md#the-sandbox-of-a-project).
- **See everything that changes before a project changes places.** **Project
  settings → Where tasks run → Change to the sandbox…** lists each mode of the project,
  its templates, schedules, triggers and agent profiles, and each approval rule: what
  it is now, what it becomes and what that means. For a schedule or trigger on
  Agent's own settings you choose the mode. A sandbox that cannot start here is
  shown first, with what to do. **Change to the host…** does the same the other way:
  what the last change altered gets its old value back, and you can add a note, such
  as why the project runs there. The settings keep a record of each change. See
  [Permissions](docs/user/concepts/permissions.md#change-a-project-between-sandbox-and-host).
- **Four modes in the sandbox.** Read only, Ask first, Unattended and Full auto,
  each with what the sandbox allows, wherever you choose or see a mode. On the host
  the six modes stay. Every task shows whether it runs in the sandbox or on the host.
- **The sandbox says where it cannot start.** A runner reports whether Docker or
  Podman answers there; its card and Settings › Health show the reason when not, a
  pool passes over it, and a task is refused before anything is made. On a Mac the
  refusal names Docker Desktop and Podman (the sandbox is not tested on a Mac yet).
  Delta Agent's own image can start the sandbox with the new `compose.sandbox.yaml`,
  which loosens that container; see [Remote access](docs/guides/remote.md#the-project-sandbox-in-the-container).
  An OpenCode older than 2.0.0 is refused with its version and how to update it, and
  older Claude Code releases no longer ask in every task whether you trust the folder.
- **A home folder per sandboxed task.** It holds no other agent's sign-in and
  nothing another task left behind. Claude Code without an API key that Delta
  Agent holds, OpenCode without a provider key it holds and agents you added share one
  home per agent instead, which no other agent's tasks see. Sign an agent in for
  the sandbox once per machine: `delta-agent container login codex --sandbox`, or
  another agent; `--account Work` does it for an added Claude account, which does
  not start there without a sign-in of its own. An admin can also let a project bring your
  own agent instructions and skills, read-only, and accept Claude Code's warning
  about skipping permission checks once for the server. See
  [Permissions](docs/user/concepts/permissions.md#the-sandbox-of-a-project).
- **Hosts and limits per project and per task.** In the sandbox, a project has its
  own hosts, memory and processor limits on top of the server's, and **More
  options** in the new-task form changes them for one task, as do **Edit task**
  while it is queued, `delta-agent task new` (`--hosts`, `--only-hosts`,
  `--cpus`, `--memory`) and the MCP tool `task_new`. A change counts for the
  next run, without a restart. An agent can only give its tasks less than it
  has; **Edit task** shows that, and a person can take it off there. For tools
  that cannot work through a proxy, a project can choose a direct network, which
  has no control per host and needs containers. New options under `[container]`:
  `max_cpus` and `max_memory`, the most a project or task can ask for, and
  `model_addresses`, for an agent that uses a model on another address.
- **The sandbox asks you.** In Ask first, a host that nobody listed, a secret set to
  "always ask" and a push wait for your answer on the task, the dashboard and
  **Waiting on me**. A command waits up to 30 seconds for it; after that the agent
  gets a message when you answer. Allow a host for the task or, as an admin, for the
  project. Delta Agent pushes the commits you allow to the task's own branch, never
  forced, and the agent never gets the Git sign-in. Unattended and Read only refuse
  without asking. A runner needs this version to ask. See
  [Questions from the sandbox](docs/user/concepts/permissions.md#questions-from-the-sandbox).
- **Connections without their token in the sandbox.** A sandboxed task's agent calls
  an MCP server through Delta Agent, which keeps the token and holds each tool to
  what an admin set for the project: allow, ask or refuse, and "only reads" for
  Read only. In Ask first a tool nobody decided about asks you, and a tool whose
  description or input changed counts as not decided again. A server that runs as a
  program gets a sandbox of its own, with the memory limit of a task: at the limit it
  is stopped and the agent reads why, and one that keeps failing waits before it
  starts again. Without containers that needs a systemd user
  session; where nothing can limit it, it does not start and the Connections page says
  so. Antigravity CLI loads connections in the sandbox too. An API connection asks once
  per task in Ask first and opens only its own host. Connections that sign in through
  the browser, or hold a sign-in for a Git host, are not available in the sandbox. A
  runner needs this version. See
  [Connections in the sandbox](docs/user/concepts/permissions.md#connections-in-the-sandbox).
- **Checks run in the task's sandbox.** A check of a sandboxed task reaches only the
  hosts that task could, with its limits, and cannot commit or see a sign-in. It
  never asks: its output names each host it was refused. In Read only it cannot
  write in the workspace. A check that cannot run this way fails with the reason; a
  runner needs this version. Checks in other projects run as before. OpenCode's
  model menu no longer names the default of such a project, since finding it ran
  the project's plugins on the host. See
  [Permissions](docs/user/concepts/permissions.md#the-sandbox-of-a-project).
- **No more permission questions inside the sandbox.** Claude Code, Codex, OpenCode
  and Antigravity CLI start there with their own checks off in every mode, and the
  sandbox alone holds the mode. An agent's own questions and plans still come to you.
  Agents you added can use every mode there. In Read only and Unattended the web search
  that Claude, Codex and Antigravity CLI do at their provider is switched off; that
  rests on the agent's own setting, and the task page says so. You trust a project's
  folder once per agent, not for every task. On a runner, Antigravity CLI in those two
  modes needs this version. Accept Claude Code's warning about skipping permission
  checks under **Agent warnings**, or each new home asks for it. See
  [Permissions](docs/user/concepts/permissions.md#the-sandbox-of-a-project).
