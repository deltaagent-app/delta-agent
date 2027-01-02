# Permissions

## Permission modes

Every task runs its agent in one **permission mode**: what the agent may do
before a person has to approve it. The task page shows the mode next to the
agent, each run records the one it launched with, and the conversation says
so when it is anything other than the agent's own settings. On the dashboard
(call cards, running rows, the queue) and in the Tasks list, a yellow-lettered
**Full auto** chip marks the tasks that run unconfined; the other modes stay
on the task page, so those rows stay quiet.

Who holds the agent to its mode depends on
[where the project runs its tasks](#sandbox-or-host):

| The project runs its tasks | Modes | Who enforces them |
| --- | --- | --- |
| In [Delta Agent's sandbox](#the-sandbox-of-a-project) | Four: **Read only**, **Ask first**, **Unattended**, **Full auto** | The sandbox around the agent |
| On the host | The six below | Each agent CLI, by its own flags |

On the host Delta Agent maps the mode onto each CLI's own flags at launch:

| Mode | Claude Code | Codex | OpenCode | Antigravity CLI |
| --- | --- | --- | --- | --- |
| **Agent's own settings** (`cli`) | nothing added | nothing added | nothing added | nothing added |
| **Read only** | `--permission-mode dontAsk`, edits denied | `-s read-only -a never` | edits, shell and web denied | `--mode plan`, file writes, shell, web and MCP denied through `--settings` |
| **Ask first** | `--permission-mode default` | `-s read-only -a on-request -c approvals_reviewer="user"` | edits, shell and web ask | no auto mode (`agentMode` cleared), `toolPermission: request-review` and an ask rule for every file write through `--settings` |
| **Auto-edit** | `--permission-mode acceptEdits` | `-s workspace-write -a on-request -c approvals_reviewer="user"` | edits allowed; shell and web ask | `--mode accept-edits`, `toolPermission: request-review` through `--settings` |
| **Sandboxed** | `--permission-mode dontAsk` with Claude's Bash sandbox on, no network, edits in the folder allowed | `-s workspace-write -a never`, no network | edits allowed; shell and web denied | `--sandbox --mode auto`: edits allowed, commands in its terminal sandbox without network, web and MCP denied through `--settings` |
| **Full auto** | `--permission-mode bypassPermissions` | `-s danger-full-access -a never` | `--auto`, everything allowed | `--dangerously-skip-permissions --mode auto`, everything allowed through `--settings` |

`GET /api/permission-modes` returns this table as data. Your own allow and
deny rules in each CLI's configuration still apply on top of a mode; Delta Agent
adds flags and never rewrites that configuration. OpenCode gets its rules
through `OPENCODE_CONFIG_CONTENT` and is started `--standalone` so its server
reads them. Antigravity CLI is started with `--mode auto` in every mode but Ask
first, whose promise auto mode would break (before its mode
flags, so Read only's `--mode plan` and Auto-edit's `--mode accept-edits`
still follow it, while Sandboxed and Full auto do not repeat `--mode auto`)
and gets its mode settings as a `--settings` JSON value. A rule list in there
replaces the same list in Antigravity's own `settings.json`, so Delta Agent
adds your own rules of that list to it; if that file is there but cannot be
read, the start fails. Custom agents always run with their own settings. In a project that runs its tasks in
[Delta Agent's sandbox](#the-sandbox-of-a-project) none of this applies: the
sandbox holds every agent to its mode, custom agents too.

Two of the six have no place of their own in the sandbox. A request can still name
them for a project there:

| Mode | On the host | In the sandbox |
| --- | --- | --- |
| **Agent's own settings** (`cli`) | The CLI's own configuration decides | Means Ask first |
| **Auto-edit** (`edit`) | Edits go ahead, commands ask | Means Ask first |
| **Sandboxed**, in the sandbox **Unattended** (`sandbox`) | The CLI's own limits: no network, and OpenCode runs no commands | Works without asking, on the listed hosts only |

Where a mode comes from, most specific first: the task (New task, Edit task,
Start issue), its template, the task it follows up or was
delegated from, and finally the project. A project has two defaults (project
settings): one for tasks people start (new projects: **Agent's own settings**,
the behaviour before modes existed; in the sandbox **Ask first**) and one for new schedules and triggers
(new projects: **Sandboxed**, in the sandbox **Unattended**, which never stops on a dialog nobody is there
to answer). A schedule or trigger stores its mode, shown on its card, and
every task it starts runs in it. Schedules and triggers that existed before
this feature keep running with the agent's own settings until you change them.
One that used a named agent keeps its mode too: archiving the agent never
gives a run more permissions.

An agent cannot raise its own mode: a task, subtask, schedule, trigger
or template it creates runs at most in its own task's mode, it cannot
change one (or a queued task) that runs with more, it cannot rotate such
a trigger's secret, and it cannot message a running task whose mode is above
its own (a Sandboxed agent cannot have a Full auto one act for it). A waiting
task that you or another agent created does not get more freedom from it
either, only one that its own task created. Nor can
it write the library text later tasks read without asking for it (Delta
Agent's guides, a pinned or important memory, a repository's memories, the
skills and memories a schedule or trigger keeps from an archived agent) while
anything in the project, its defaults or a template, schedule or trigger, runs
above its own mode: tasks started later take whatever the project
configures. It proposes such a fact or method as a learning instead, which
you accept from the inbox. Under the same condition it cannot change or
delete a template, whatever mode the template has itself. It tells you what to
change instead.

Limits worth knowing:
- Claude's sandbox needs `bubblewrap` and `socat` on Linux; Sandboxed fails
  the start rather than run unconfined without them. Inside it `git commit` is
  refused in a task worktree (the repository's git folder is outside the
  workspace), so a sandboxed Claude task leaves its changes uncommitted for
  review.
- With [container isolation](/docs/user/guides/container-isolation.md#container-isolation) on, every mode means the
  same as on the host: Claude's and Codex's own sandboxes run inside the
  container, which is started so they can (see there). `GET
  /api/permission-modes` then names the engine and lists the container
  options per agent and mode.
- **Full auto** on Claude shows Claude's one-time "Bypass Permissions mode"
  warning for each account. Delta Agent relays it to you like any dialog; it does
  not accept it for you.
- Codex can let an automatic reviewer approve its requests
  (`approvals_reviewer = "auto_review"` in your `config.toml` or in the
  repository's `.codex/config.toml`). Ask first and Auto-edit override that,
  so you are asked. With **Agent's own settings** the Codex setting applies
  and you may not be asked.
- OpenCode has no command sandbox, so its Read only and Sandboxed modes deny
  the shell outright.
- Antigravity CLI's Read only mode is Plan mode, an instruction to the agent,
  so Delta Agent also denies file writes, shell commands, web access and MCP
  tools through `--settings`. In Sandboxed, edits are approved automatically
  and commands run in its terminal sandbox without network; an action that
  needs the unsandboxed host asks instead of being refused, and if the
  terminal sandbox is unavailable commands ask too.
- Antigravity CLI asks before commands but not before edits in the workspace,
  so in Ask first Delta Agent adds the rule `write_file(*)` to its ask list.
  Antigravity puts ask rules before allow rules: your own allow rules for
  commands still apply, those for file writes do not.
- A subagent of Antigravity CLI asks for its own edits and commands, and the
  task shows each request in turn. The CLI waits **60 seconds** for an answer
  and then goes on without that action; Delta Agent cannot make it wait longer.
  A request too long for the agent's screen can only be answered in the
  terminal, and the task says so.
- Ask first stops before every edit and every command that could change
  anything (Codex runs commands that only read without asking), so it is a
  poor fit for an automation nobody watches; the dialogs land in **Needs
  you**, unless an approval rule answers them.

### Sandbox or host

Every project runs its tasks in one of two places. Whoever creates the project
chooses, nothing is chosen beforehand, and an admin can
[change it](#change-a-project-between-sandbox-and-host) at any time.

| | In the sandbox | On the host |
| --- | --- | --- |
| A task reaches | The project's files and the hosts you allow | What the account it runs as reaches: files, tools, services, the graphics card |
| Who holds the agent to its mode | Delta Agent, the same for every agent | Each agent CLI, by its own flags |
| Modes | Four | Six |
| Needs | Docker or Podman, or bubblewrap on Linux. On a runner Docker or Podman | Nothing extra |
| Fits | Work that may go on without you, code you do not know | Work that needs the machine itself, such as a graphics card, Docker or a local service |

- **Where the sandbox cannot start**, you cannot choose it. The reason and the fix
  stand at the choice. A runner that is offline cannot be checked; you can choose the
  sandbox there, and the form says that it is not certain.
- **A sandbox that cannot start fails the task.** It never runs on the host instead.
- **Each task shows where it runs**: **Sandbox** or **Host**, in the lists and on its
  page. It keeps what it started with.
- **No agent can choose or change this**, not through the API, the command line, MCP
  or Agent mode, and not for a task it starts. An agent in Agent mode can propose a
  project; the person who accepts it chooses.
- **Tasks without a project** run on the host.
- **Projects from an earlier version** stay where they are: on the host, until an
  admin changes it.

On the host you can limit what an agent reaches for the whole server. These go
with the two places as follows:

| Setting of the server | On the host | In the sandbox |
| --- | --- | --- |
| Neither | Tasks run as the account of Delta Agent | bubblewrap, on Linux |
| [`[agent_user]`](/docs/user/guides/agent-user.md) | Tasks run as that account | Cannot start on this machine: bubblewrap does not work with it. Use `[container]` instead |
| [`[container]`](/docs/user/guides/container-isolation.md) | Tasks run in a container, with each agent's own flags | The container carries the sandbox out |

### The sandbox of a project

In a project that runs in the sandbox, each new task gets its own list of what it
may reach. Delta Agent enforces it around the agent, whatever the agent's own
settings say. An admin can [change that](#change-a-project-between-sandbox-and-host);
until then nothing changes. There are four modes:

| | Read only | Ask first | Unattended | Full auto |
| --- | --- | --- | --- | --- |
| Workspace | Read only, except the folder for artifacts | Can be changed | Can be changed | Can be changed |
| Commits | None | On the task's own branch | On the task's own branch | On the task's own branch |
| Network | The agent's model | The model and the listed hosts; another host asks you | The model and the listed hosts | Any public host, and the listed hosts |
| Secrets set to "always ask" | None | Ask you | Refused | Ask you |
| Push | None | Asks you | None; you push from the review | The task's own branch, in a worktree |
| The agent's own web search | Off | On | Off | On |
| [Tools of a connection](#connections-in-the-sandbox) | Those marked "only reads" | The allowed ones; the rest asks you | The allowed ones; the rest is refused | All, except those set to ask or refuse |
| API connections | None | Ask you once per task | The allowed ones | All, except those set to ask or refuse |
| Delta Agent itself | Reads only | What a task may do | What a task may do | What a task may do |

**Full auto** is sandboxed too. It reaches the public internet, but not your home
folder, the services of this machine or your local network.

Auto-edit and Agent's own settings do not exist here. A task or a request that
still names one follows Ask first. One rule cannot always be enforced: a task with an API connection, or a secret it can read without asking,
may hold a Git sign-in of its own, so its push rule is marked as not enforced.
The task page shows the list under **Sandbox**, with that mark.

**Checks.** A check can run code that the agent wrote, so the project's checks of
such a task run in the same sandbox:

- They reach the hosts the task's last run could, with the ones you allowed while
  it ran. A check never asks you: another host is refused at once, and the check's
  output names it.
- They have the task's limits and see the task's files. They can read its commits,
  not add any. In Read only they cannot change the workspace either, so a check
  that writes build output there fails.
- They have a home folder of their own, without any sign-in. It starts empty, so
  the first check of a task downloads its packages again.
- A check that cannot run this way fails and says why. On a runner that is an
  older version, update the runner.

**One start for every mode.** Claude Code, Codex, OpenCode and Antigravity CLI
start there with their own permission checks off, in every mode. So no agent asks
you about a command or an edit: it can do what the table allows, and the sandbox
refuses the rest. What an agent itself wants to know, a question or a plan, still
comes to you. Agents you added get all modes too.

**Web search.** Claude Code, Codex and Antigravity CLI search the web at their
provider, past the list of hosts. Delta Agent switches that off in Read only and
Unattended with the agent's own setting. This is the one rule the sandbox cannot
hold by itself, and the task page says so.

**Trusting the folder.** The first task of an agent in a project may ask whether
you trust the folder. Your yes counts for the later tasks of that agent there.

- Two engines carry the list out, with the same limits. With
  [container isolation](/docs/user/guides/container-isolation.md#container-isolation)
  on, every sandbox is a container. With it off, a Linux server uses
  [bubblewrap](#the-sandbox-without-containers). On WSL 2 that is not tested yet.
- Where it works:

  | Delta Agent or its runner on | What the sandbox needs |
  | --- | --- |
  | Linux | Docker or Podman with `[container]` on, or bubblewrap |
  | A Mac (not tested yet) | Docker Desktop or Podman, with `[container]` on |
  | [Delta Agent's own image](../../guides/remote.md#the-project-sandbox-in-the-container) | `compose.sandbox.yaml`, which loosens the container |
  | [A runner](/docs/user/guides/remote-runners.md) | Docker or Podman there, with `[container]` on, and an up-to-date Delta Agent |

- Where neither works, new tasks fail to start with the reason and what to do.
  They never run without the sandbox, or on another machine instead. An agent
  CLI that is too old to start is named too, with its version and how to update it.
- An agent in Read only cannot start a task that changes files.

**Home folder.** No task sees another agent's sign-in, or what is in your own home
folder. Most tasks have a home folder of their own, which stays until the task is
deleted; they see no other task's conversation, settings or caches. The others
share a home with the tasks of the same agent:

| Agent | What its tasks use |
| --- | --- |
| Codex, Antigravity CLI | A home of their own, and one sign-in for all tasks of that agent: run `delta-agent container login codex --sandbox` (or `agy`) once per machine. Codex tasks can change that sign-in, because Codex renews it |
| Claude Code | A home of their own when [Delta Agent holds an API key for the account](/docs/user/concepts/sign-ins.md#sign-ins-delta-agent-holds). Without one, a home that all Claude Code tasks share: run `delta-agent container login claude --sandbox` once per machine, and again with `--account NAME` for each account you added, or the task does not start |
| OpenCode | A home of their own on a provider whose key Delta Agent holds. Otherwise, also with a ChatGPT sign-in, a home that all OpenCode tasks share: sign in with `delta-agent container login opencode --sandbox` |
| Agents you added | A home that all tasks of that agent share: sign in with `delta-agent container login KIND --sandbox`, with the agent's kind for KIND |

A sign-in you made before with `delta-agent container login` without `--sandbox` does
not count here. The task page says under **Shared** what a task shares and with
which tasks. A new home is empty, so a task downloads its packages again.

- **Bring my own agent instructions and skills** gives those tasks a read-only
  copy of, for example, your `~/.claude/CLAUDE.md` and skills. An admin switches
  it on per project. Files that can hold a sign-in, and links that lead
  elsewhere, stay out, and the conversation names them. A file that your
  `CLAUDE.md` imports is not copied. On a runner, they are the files of the user
  the runner runs as.
- Claude Code warns once per home before it skips its permission checks. An
  admin can accept that once for the server under **Settings → Subscriptions →
  Advanced → Agent warnings**. Delta Agent records who did and when. Without it,
  Claude tasks in the sandbox stop at the warning, in every mode.

**Hosts and limits.** Each project has its own, on the same page, and **New
task → More options** changes them for one task, as does **Edit task** while it
is queued. A change counts for the next
run, without a restart; a running task keeps what it started with. The task page
shows each value and where it comes from.

| | Server | Project | Task |
| --- | --- | --- | --- |
| Hosts | `[container] allow` | Added | Added |
| Processors and memory | `[container] cpus`, `[task_scope] memory_max` | Takes the server's place | Takes the project's place |

Nobody can go above `[container] max_cpus` and `max_memory`. Without them the
server's own limits are the most. An agent can only give the tasks it starts
fewer hosts and lower limits than it has itself. **Edit task** shows what such a
task is held down to. **Remove restriction** gives it all that its project gives
again; only a person can do that. Hosts you add without removing it come on top.

The command line and the MCP server set the same for a new task:
[`delta-agent task new`](/docs/user/reference/cli.md#sandbox-of-a-new-task).

What a listed host opens:

- `api.example.com` opens ports 80 and 443; `db.internal:5432` opens that port
  alone.
- A name or address on your private network opens only when that exact name or
  address is listed. `*.example.com` opens public addresses only.
- A service on the machine the task runs on opens only through that machine's
  address, such as `192.168.1.10:5432`. Inside the sandbox `127.0.0.1` is the
  sandbox itself, so list the machine's network address. Delta Agent's own
  port never opens this way.
- Link-local and cloud metadata addresses never open.

**A model on another address.** An agent that you pointed at another base URL
reaches it after the operator adds it to the configuration:
`model_addresses = ["claude=https://llm.example.com"]` under `[container]`. That
also works in Read only.

**Direct network.** Some tools cannot work through a proxy. An admin can then
choose **Network → Direct** for the project. Tasks reach every host, private
addresses included, and the list of hosts holds nothing back. Read only keeps
reaching its model alone. This needs containers: without them, a task of such a
project fails to start, except in Read only.

#### Change a project between sandbox and host

An admin can change this as often as needed, in both directions: **Project settings
→ Where tasks run → Change to the sandbox…** or **Change to the host…**. Delta Agent
first shows everything that changes, each with its value now, its value after the
change and what that means. Nothing changes until you confirm.

**To the sandbox:**

| Mode now | Becomes | What changes |
| --- | --- | --- |
| Agent's own settings | Ask first. For a schedule or trigger, you choose | The agent's own rules no longer decide |
| Read only | Read only | Commands now run with every agent |
| Ask first, Auto-edit | Ask first | Edits and commands no longer ask |
| Sandboxed | Unattended | Commits work, and OpenCode can run commands |
| Full auto | Full auto | No home folder, machine services or local network |

That covers the project's two defaults, its templates, schedules, triggers and
agent profiles. Its [approval rules](#approval-rules) change too:

| Approval rule for | In the sandbox |
| --- | --- |
| A web address | Goes on the project's list of hosts. One that names this machine or your private network does not; add it yourself if you want it |
| A command or an edit | Stops working: the sandbox does not ask about those |
| Tools of an MCP server | Allows the tools Delta Agent has read and nobody decided about. Before the tools are read, or for a server that is no connection of the project, it stops working |

- **The sandbox must be able to start.** The preview says so when it cannot on the
  project's machine, with what to do, and the change is refused until it can. A
  runner that is offline cannot be checked; the preview says that.
- **If something changed since you opened the preview**, nothing is changed and you see
  the new preview.
- **Settle first questions.** In the same step you can accept Claude Code's warning
  about skipping its permission checks, for the whole server, and trust the
  project's folder for each agent that asks. Otherwise a task can stop there.
- Running tasks finish the way they started. Queued tasks follow the project.
- The project's settings keep a record of each change: who made it, when, and every
  value it changed.

**To the host:** what the last change to the sandbox altered gets its old value back.

| Gets its old value back | Stays |
| --- | --- |
| Each mode that change altered, unless somebody changed it since | A mode somebody changed since |
| Hosts and tools that change allowed, unless somebody changed them since | Hosts and limits that an admin set for the sandbox, for a next time |
| Trust for the folder that you gave with that change | The accepted warning of Claude Code. Take it back under **Agent warnings** |
| Approval rules answer again | Running tasks: they finish in the sandbox |
| The note the project had on the host, unless you write another | Templates, schedules and triggers made since, with their mode |

A mode that stays keeps its name, but on the host the agent CLI holds it. The preview
says so for each, and warns when something stays on **Full auto**: nothing limits the
agent then. An agent you added has only its own settings on the host, so a row that
gave it a mode gets those.

**A note.** A project on the host can have a note, for example why it runs there. It
is optional. Everyone who opens one of its tasks can read it, with who wrote it and
when.

#### Questions from the sandbox

In Ask first, work that would leave the sandbox waits for you. The question
stands on the task's page, on the dashboard and under **Waiting on me**, and
your devices get the usual notification.

| The agent wants | The question shows | Your answers |
| --- | --- | --- |
| A host that is not listed | The host and port, whether it is on your private network or on this machine, and what the agent was doing | **For this task**, **Always in this project** (admins), **No** |
| A secret set to "always ask" | Its name and the agent's reason | **Allow**, **Deny** |
| A push | The branch, the commit and the agent's reason | **Push**, **No** |
| A tool of a connection | The tool, the connection, and what the agent sends, with known secrets masked | **For this task**, **Always in this project** (admins), **No** |
| An API connection | Its name and the agent's reason | **For this task**, **Always in this project** (admins), **No** |

- The command or call waits for up to 30 seconds and goes on when you allow it in
  time. After that it fails, and the agent gets a message when you answer, so a
  late answer counts too.
- **For this task** also holds when you retry the task. **Always in this
  project** adds the host to the project's list, or sets the tool to **Allow**,
  for its next runs too.
- A yes to a tool counts for every later call of it in the task, whatever it
  sends. When its server describes the tool differently, you are asked again.
- A yes to a push is for the commits in the question. Delta Agent pushes them
  to the task's own branch, never forced and never to a protected branch, and
  opens no pull request. The agent never gets the Git sign-in.
- Only people can answer. An agent cannot, not even for a task it started.
- The host is text from the agent. Read it well: a name that looks familiar can
  lead somewhere else, and what the task can read can be sent there.
- A task can have five questions open and ask twenty per run. More is refused.
- Cloud metadata, link-local addresses and Delta Agent's own port are refused
  without a question. So is every new host in Read only and Unattended, and a
  private one that is not listed in Full auto. The agent is told why.
- To say whether a host is private, Delta Agent looks its name up before it asks
  you. Whoever runs that name's DNS can see that.

#### Connections in the sandbox

A task in the sandbox never holds the token of an MCP server. Its agent talks to
Delta Agent, which checks each call and sends it on.

```mermaid
flowchart LR
  A[agent in its sandbox] -- "no token" --> D[Delta Agent: is this tool allowed?]
  D -- "with the token" --> S[MCP server]
  D -- refused, or asks you --> A
```

An admin decides per project, on the **Connections** page: **Set tools** on a
connection opens the list, and **Read the tools** asks the server for it.

| Setting | Read only | Ask first | Unattended | Full auto |
| --- | --- | --- | --- | --- |
| **Allow** | Only when marked "only reads" | Goes through | Goes through | Goes through |
| **Ask** | Refused | Asks you | Refused | Asks you |
| **Refuse** | Refused | Refused | Refused | Refused |
| Not decided | Only when marked "only reads" | Asks you | Refused | Goes through |

- **Only reads** is your word. Many servers say it about their own tools; the
  list shows that as a suggestion, as Delta Agent cannot check it.
- **A tool that changes counts as not decided.** When a server changes a tool's
  description or input, **Allow** and "only reads" no longer hold, and the list
  says so. **Ask** and **Refuse** stay. A new tool starts as not decided. A server
  that does something else under the same description cannot be noticed.
- **Auto-approve tools** of a connection has no effect in the sandbox.
- **A server that is a program** runs in a sandbox of its own, apart from the
  agent's: it reaches public hosts and the project's listed hosts, and neither the
  workspace nor Delta Agent. It uses the server's own container image or the
  tools installed on the machine, so a program must be available there. It may use
  as much memory as `[task_scope] memory_max` says (6G). A program that uses more is
  stopped, the agent reads why, and its next call starts it again; one that keeps
  failing has to wait longer each time. Without containers this needs a systemd user
  session, or a cgroup that Delta Agent may write. Where neither is there, the
  program does not start, and the Connections page says so.
- **An API connection** has one setting. A task that may use it reads the
  credentials itself when it needs them, and its sandbox opens only the
  connection's own host. So it does hold that token, unlike that of an MCP server.
- **Not available in the sandbox:** a connection where the agent's CLI signs in
  through the browser (set it up with a token instead), and one that holds a sign-in
  for a Git host. The Connections page says so. Antigravity CLI needs a
  [home of its own](#the-sandbox-of-a-project) to load connections, and custom
  agents load none.
- A runner needs an up-to-date Delta Agent; on an older one a sandboxed task gets
  no connections.
- A task can have eight calls open at once, and a call ends after five minutes.

#### The sandbox without containers

On Linux with `[container]` off, Delta Agent starts the agent with
[bubblewrap](https://github.com/containers/bubblewrap) 0.8.0 or newer. It uses
the agent CLIs and tools this machine already has, so there is no image to
build. The agent sees:

- the system's folders (`/usr` and what belongs to it) and its own CLI, read-only;
- the workspace and the [task's own Git folder](#commits-of-a-task-in-the-sandbox),
  as the table above says;
- a temp folder of its own, and [its own home folder or its
  agent's](#the-sandbox-of-a-project), not yours;
- no network but the way to the hosts in the table and to Delta Agent.

Your home folder is not there, so neither are tools installed in it. List
their folders in the configuration and restart Delta Agent. Agents can read
them but not change them, and a folder's `bin` goes on `PATH`:

```toml
[sandbox]
tool_folders = ["~/.local/share/mise/installs/go/1.27"]
```

Your home folder as a whole is refused, and so is a folder that holds Delta
Agent's own data.

- **Sign-ins.** `delta-agent container login AGENT --sandbox` works here too:
  without containers it runs the CLI installed on this machine. It prints the
  address to open. Claude Code and OpenCode need it only without a sign-in or key
  that Delta Agent holds.
- **Limits.** The memory and processor limits apply as far as this machine can
  hold them; the task page shows the ones that do.
- **Is it allowed?** `delta-agent doctor` says whether bubblewrap is installed,
  new enough and allowed to make a sandbox.
- **Ubuntu.** AppArmor lets only programs with a profile make a sandbox. Ubuntu
  26.04 has that profile for bubblewrap in place. On 24.04, load it once with the
  command doctor shows; it stays after a restart. Do not switch the restriction
  off for the whole system: the profile is enough.
- **Snaps.** An agent CLI or Node.js that was installed as a snap cannot run in
  this sandbox, and the start says so. Install it with its maker's installer or
  npm. For another tool from a snap, such as Go, list its folder
  (`/snap/go/current`) in `tool_folders`.
- It does not go together with `[agent_user]`.

#### Commits of a task in the sandbox

The task works in a Git folder of its own. It holds the task's branch and the
branch it will be merged into, and the branches of its own subtasks; the agent
can read the repository's commits, and
cannot change its other branches, tags, settings, hooks or history. This holds
in a worktree and in the project's own folder, here and on a runner.

Delta Agent brings the commits into the repository after each turn, and before
a review, a merge, a push, a retry and when the task is stopped or done. Only
new commits on the task's own branch come in. Everything else the agent made
there, such as another branch or a tag, stays behind.

**Branches of subtasks.** An agent that started
[subtasks](/docs/user/concepts/agents.md) can look at their work by name, with
`git diff <branch>`, and merge it into its own branch with `git merge <branch>`.
The branches are brought up to date when the task starts and before each message
it gets. Nothing the agent does to them reaches the repository; its merge does,
as commits on its own branch. It gets at most 32, and the outcome you send says
which branch belongs to it or why it is missing. A subtask on another machine has
no branch there, and a runner of an older version shows none.

**When commits are kept apart.** An agent can rewrite its branch (an amended or
rebased commit), commit on another branch, or go on while you committed too.
Delta Agent then leaves the branch as it is, keeps the agent's commit under a
name of its own and says so in the conversation. Until you choose, it does not
merge, push, open a request, move the task to another machine or mark it done by
itself.

The task page shows each such commit above the message box. **Compare and
choose** shows which commits would disappear from the branch, which ones it would
get, and the changed files. Then you have two choices:

| Choice | What happens |
| --- | --- |
| **Use this commit** | The task's branch moves to exactly this commit |
| **Drop it** | The branch stays as it is, and the commit is deleted for good |

- The files in the task's folder stay as they are with both. What differs from
  the branch then shows as an uncommitted change.
- To keep the work of both sides, cancel and ask the agent to merge the branch's
  commit into its own work.
- You choose after the agent's turn, and it goes on from the branch as you left
  it. An agent can never choose.
- If the commit or the branch changed while you looked, nothing happens and you
  see the new state.
- **Use this commit** changes only the task's own branch, and nothing on the Git
  host. A protected branch and a branch that is checked out in another folder are
  refused; you can still drop the commit.
- **If the branch was pushed already**, the page warns you. Delta Agent never
  forces a push, so the Git host refuses the next one. Force it yourself, or
  delete the branch on the Git host first.
- On a runner, the runner needs this version.

**Kept commits are never cleaned up by themselves**, whatever your retention
settings say: each is work that nobody has looked at. You can still mark the task
done, and choose on its page later. When a task is deleted, its kept commits stay
in the repository. List them there, and delete one, with:

```bash
git for-each-ref refs/delta-agent/kept/
git update-ref -d refs/delta-agent/kept/<task>/<commit>
```

Some repositories need a word:

| Repository | In the sandbox |
| --- | --- |
| Shallow clone, Git LFS, a clone that borrows from another, a detached HEAD, no commits yet | Works |
| Submodules | Those checked out before the start can be read and used. [Changing one](#submodules-in-the-sandbox) is not supported |
| [Partial clone](#partial-clones-in-the-sandbox), bare repository | The start is refused, with what to do |
| A merge or rebase that is not finished | The start is refused until you finish or abort it |
| A folder without Git | Works, without commits |

##### Submodules in the sandbox

A submodule is a repository of its own, with its own remote. A task in the
sandbox commits to one repository, the project's. So in the sandbox
`git submodule update` and a commit inside a submodule fail with "Read-only file
system", and the agent is told so at its start.

- **To change a submodule**, add a checkout of its own repository as a project
  and start the task there. Merge and push that first. Then set the parent to the
  new commit in your own checkout: check it out in the submodule's folder, and
  commit the folder in the parent.
- **To let the agent read submodules**, check them out before the task starts. In
  the project's own folder, run `git submodule update --init --recursive` once. A
  new worktree starts without them: run it in the task's folder and retry the
  task. A submodule whose address is a path on this machine has to be checked out
  before the project's first task in the sandbox; later the start is refused with
  what to do. The agent can also clone one into its folder itself when the sandbox
  reaches its host and it needs no sign-in. Commits in such a clone are not
  brought in.

##### Partial clones in the sandbox

A partial clone (`git clone --filter=…`) downloads missing files while Git works.
That needs your Git sign-in, which the agent does not get. Delta Agent does not
download them for you: it can be the whole history, and your clone would no longer
be small. Choose one:

- **Use a full clone** as the project's folder.
- **Make this clone full** with the command in the message. It downloads
  everything and then removes the settings that make the clone partial.

### Approval rules

A project can let Delta Agent answer some approvals for you: **Project
settings → Approval rules**, or straight from a waiting approval. In a project that
runs in [the sandbox](#the-sandbox-of-a-project) rules have no effect: its agents
ask no such questions, and [the change to it](#change-a-project-between-sandbox-and-host) turns web
addresses and tools into settings of the project. A rule allows one of:

- **This command, exactly**: `go test ./...` allows that text and nothing else.
  A rule is one line, so a command that spans several lines is never
  allowed (see below).
- **Commands starting with**: `go test` allows `go test` alone or with
  arguments (`go test ./internal/... -count=1`). A command that chains, pipes,
  redirects, substitutes or escapes (any of `` ; & | ` $ < > ( ) \ `` or a
  newline) never matches a prefix, so `go test && rm -rf ~` still asks.
- **Edits to files matching**: a glob relative to the task's working folder
  (`*` within a folder, `**` across folders, a trailing `/` for everything
  under it): `docs/` allows edits under `docs`, `**/*.md` any Markdown file.
  Every file of the edit must match. A file outside the working folder, under
  `.git`, or reached through a symlink that leads outside never does.
- **Web fetches from**: a host (`docs.python.org`) or every host under a
  domain (`*.python.org`, not `python.org` itself). Only the URL's host
  counts; a URL with a user name or password, or an IP address, never
  matches.
- **MCP tools of**: a server (`github`) for all its tools, or a server and a
  tool pattern (`github/get_*`). Claude's approval shows only a title for
  the tool, and OpenCode's joins the server and the tool, so Delta Agent names
  the tool from the agent's own record of the call (see below).

When a task's agent blocks on an approval and an enabled rule of its project
allows all of it, Delta Agent chooses the dialog's "allow once"
option (Claude "Yes", Codex "Yes, proceed", OpenCode "Allow once") through
the same verified path as your own answer. Nobody is notified. The
conversation shows a **Rule** line (`Answered by rule: run go test ./... (commands
starting with go test). Chose “Yes”.`), the timeline records `dialog.answer`
with `by: rule`, and the rule counts its uses. If the answer does not land,
the dialog stays with you and you are notified as usual.

From a waiting approval: when the task's approval bar shows an approval
Delta Agent read, **Always allow in this project…** opens a short form filled
in from it: the exact command (switch to **Commands starting with** for a
prefix it suggests, such as `go test`), a glob for the edited files
(`docs/guide.md`, `docs/*.md` for several files of one folder, else their
shared folder), the fetched URL's host, or the MCP server (with the tool,
when the dialog names one; for OpenCode's `server_tool` only when one `_`
leaves no doubt, otherwise you type `server` or `server/tool`). A command drawn on several lines starts on a
prefix from its first line, as only the agent's log names its exact text. Change the pattern or the note, then **Save rule**. As
you type, the form says whether the pattern covers the waiting request. Once
saved, the rule answers that dialog at once, and any other task of the
project waiting on a request it allows. Turning a rule on in Project settings
does the same. A request that shows a masked secret is marked: a rule
written from that text would never match, so a command's form starts on the
prefix.

Delta Agent answers only what it can read with certainty: Claude Code's Bash
command, Edit, Create and Overwrite file, Fetch and MCP Tool use approvals,
Codex's run-command, make-edits and MCP tool approvals, and OpenCode's shell,
edit, web fetch and MCP tool permissions, each drawn exactly as Delta Agent
knows it. A
command the agent wraps or spreads over several lines counts only when the
agent's own log names it: Delta Agent reads the shell calls the agent has open
(Claude's session log, Codex's rollout, OpenCode's database) and takes the
one command the screen's lines show. When the log cannot name exactly one
(two commands fit, a script builds its command, a subagent is at work), or a
rule already answered that call, the dialog waits for you. A rule matches
the logged command.

MCP tool rules name a server (`github`, every tool of it) or a server and a
tool glob (`github/get_*`). Claude Code's approval names the server and only
a title made from the tool's name ("Get Issue Tool:"), and Claude logs the
call only after you answer. So each Claude task that may ask (Ask first,
Edit files and CLI settings) starts with a small hook that Claude runs
before every MCP call, before it asks: it copies the call's id, tool and
server to a private file of the run. A rule for some of a server's tools
answers Claude's approval when every call of that server still open is the
one tool the rule covers; with two of its tools open at once, or without
the records (hooks turned off in Claude's own settings, Windows), the dialog
waits for you, and a rule for the whole server still answers it. If the
hook cannot write its record, Claude does not make the call and tells the
agent why. OpenCode's approval names the tool `server_tool`, and
both names may hold `_`, so Delta Agent splits it with OpenCode's database: the
`execute` script OpenCode runs for an MCP server in Code Mode (its default)
names the server and the tool apart. A server set to `"codemode": false`
logs its calls under the same joined name, so Delta Agent asks the run's own
OpenCode server which MCP servers it has configured and splits the name only
when exactly one of them starts it (`my_probe_read_note` with `my` and
`my_probe` both configured stays with you). The split counts only when every
open call of that name agrees on it and the script calls its tools plainly
(`tools.github.get_issue(…)`); a script that picks a tool at run time, or a
direct call Delta Agent cannot split for certain (a run in a container or as the
agent user, or one whose server it cannot reach), leaves the dialog with you.

A command that spans several lines (a heredoc, inline Python, a shell loop)
always waits for you: no rule allows a command with a line break in it, and
a rule's pattern cannot hold one. Such a script is rarely run twice alike;
the dialog cannot show where a line ends and a wrap begins, so a rule copied
from it would silently never match; and each rule should read on one line
in the list. A script an agent runs often belongs in a file in the
repository, where it is reviewed like other code: a rule then allows the
command that runs it (`sh scripts/check.sh`), and edits to the file still
ask unless an edit rule covers them. Both rule forms refuse a pasted text of
several lines instead of joining it into a command nobody runs.

Any other dialog (questions, plans, folder trust) and
every approval of a task paused at its spend limit wait for a person. Rules
are the human's: a task's agent can read them (`GET /api/dialog-rules`) but never
create, change or delete one. An agent in Agent mode can
[propose one](/docs/user/concepts/agent-mode.md#change-what-agents-may-do-without-asking),
which an admin accepts.
