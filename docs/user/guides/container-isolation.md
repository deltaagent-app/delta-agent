# Container isolation

## Enabling container isolation

The other way to keep an agent away from your home directory works on Linux
and macOS with Docker or Podman, with no sudo, ACLs or systemd. Each task's
agent runs in a container that sees only the task's workspace, the
repository's git folder and a home of its own, and the project's checks run
in one like it.

```toml
[container]
enabled = true
```

Restart Delta Agent. A Claude account whose API key Delta Agent holds (Settings →
Subscriptions → Advanced → Sign-ins, see [Sign-ins Delta Agent holds](/docs/user/concepts/sign-ins.md#sign-ins-delta-agent-holds))
needs nothing more: its runs use that key in the container too. Sign
every other agent in once inside the container home (`claude` asks on its
first start; leave it with `/exit`), and each added Claude account with
`--account` and its name. For Antigravity CLI, `delta-agent container
login agy` prints a sign-in URL and asks for its code; when the engine runs
in a VM (no host networking) it passes `--no-browser`, so the URL can be
opened on your machine:

```bash
delta-agent container login claude     # also: codex, opencode, agy
delta-agent container login claude --account Work   # an added Claude account
delta-agent doctor                      # runtime, image, sign-ins, isolation probe
```

The first task builds Delta Agent's agent image (Node with `claude`, `codex`,
`opencode` and `agy`), which takes a few minutes; `delta-agent container build` does it
ahead. A project whose repository has a `.devcontainer/devcontainer.json`
runs in the image it describes instead (its image, Dockerfile or Docker
Compose service, with its features installed), with the agents added, so its
own toolchain (Go, Rust, a Python version) is there for the agent and the
checks; see [Project images](/docs/user/guides/container-isolation.md#project-images-devcontainers). By default a
container reaches the internet but, under a Linux engine, not services on
your machine's loopback (Docker Desktop and a Podman machine forward
`host.docker.internal` there); it reaches Delta Agent's API (and the project's
secrets) through its run's own gateway, with the run's token only.
`network = "allowlist"` takes the internet away too: the agent then reaches
only its model API and the hosts you list in `allow`. It cannot be combined
with `[agent_user]`. How a run works is under
[Container isolation](/docs/user/guides/container-isolation.md#container-isolation).

## Container isolation

`[container] enabled = true` runs every task agent in a Docker or Podman
container instead of on the host. It needs neither sudo nor systemd, so it
also works on macOS (Docker Desktop, or Podman's machine) and on WSL without
systemd.

```toml
[container]
enabled = true
# runtime = ""     # docker or podman; empty: podman, else docker
# image = ""       # the default image; empty: Delta Agent's built-in one, built on first use
# network = "full" # full: internet, not this machine's services (Linux); allowlist: only the model API and allow; host: share the host network
# allow = []       # with network = "allowlist": hosts besides the model API, e.g. "github.com", "*.npmjs.org"
# cpus = ""        # e.g. "2"; empty: no CPU cap
# max_cpus = ""    # the most a project or task can ask for in the sandbox; empty: cpus
# max_memory = ""  # the same for memory, e.g. "16G"; empty: [task_scope] memory_max
# model_addresses = [] # a model on another address, e.g. "claude=https://llm.example.com" (sandbox only)
# home = ""        # default: <data dir>/container-home
```

At every start the task's wrapper (first on the pane's `PATH`, as with a task
scope) runs `<engine> run --rm --init -it` with:

- the workspace and the repository's git folder mounted read/write at their
  own paths, so paths in the agent's transcripts are host paths. The git
  folder's `hooks` and `config` are mounted read-only, and `.git` itself
  cannot be moved or replaced: a hook or
  `core.fsmonitor` written there would otherwise run on your machine the next
  time you run git. See [Git on your machine](#git-on-your-machine) for what
  this does not cover.
- the container home mounted at its own path as `$HOME`. The agents' sign-ins,
  settings and transcripts live there, apart from yours, and Delta Agent reads
  the transcripts from it. A Claude account signed in there with
  `--account` has its own folder, `~/.claude-accounts/<id>`; the others share
  the home's one sign-in, unless Delta Agent holds an API key for the account.
  In a project with
  [the sandbox](/docs/user/concepts/permissions.md#the-sandbox-of-a-project) on,
  most tasks have a home of their own instead. The first use copies your git `user.name` and
  `user.email` into it, so commits are attributed as on the host.
- the run's environment passed by name (`--env NAME`), never by value, so a
  connection value never reaches the engine's command line.
- `[task_scope]`'s limits: `memory_max` as `--memory`, `memory_high` as the
  reservation and `memory_swap_max` on top as swap (none with the task scope
  off), and `cpus` as `--cpus`.
- no privileges: `--cap-drop ALL` and `no-new-privileges`. The agent runs as
  your uid: `--user` with a generated `passwd` entry on a rootful Docker,
  `--userns keep-id` on Podman, the container's root (which is you) on a
  rootless Docker. There the container also gets `IS_SANDBOX=1`, without
  which Claude Code refuses Full auto (`bypassPermissions`) to root. In a
  project image (a devcontainer's, or one the project names) the layer
  renumbers the user the image is made for to your uid (0 on a rootless
  Docker), chowns its files to you, gives the agent its groups, and writes
  its `passwd` entry with the container home as yours, so `--user` gives
  your uid alone and the engine reads the image's own groups and names, with
  none generated (see **The agent's user** under
  [Project images](/docs/user/guides/container-isolation.md#project-images-devcontainers)).
- on the `full` and `allowlist` networks, the run's gateway folder mounted
  read-only at `/run/platform` (on an engine that runs containers in a VM,
  the volume of the run's relay container instead), and a relay started
  before the agent (see [Container networks](/docs/user/guides/container-isolation.md#container-networks)).

herdr and the built-in host recognise an agent by the name of the pane's
foreground process, which would otherwise be `docker`: the wrapper therefore
starts the engine through a link named after the agent
(`task-scope/<task>/bin/.container/claude`). The wrapper also sets the
variables that choose the engine (`DOCKER_HOST`, `DOCKER_CONTEXT`,
`DOCKER_CONFIG`, `DOCKER_CERT_PATH`, `DOCKER_TLS_VERIFY`, `CONTAINER_HOST`,
`CONTAINER_CONNECTION`, `CONTAINER_SSHKEY`, `CONTAINERS_CONF`,
`CONTAINERS_STORAGE_CONF`) exactly as the server has them, and unsets the
ones it has not: the pane's shell, herdr or the built-in host may have been
started with others, and would otherwise run the container on another engine
(a rootful Docker, as real root, for a rootless one). These names are never
passed into the container. The image is built (or a custom
one pulled) before the agent is typed; its output goes to
`<data dir>/container/build.log`. Codex's flag probe and OpenCode's
`opencode api` calls (model list, default model, a new session) run in a
container too, so they read the container's own CLIs and data. Containers
are named `delta-agent-<run id>` and labelled with the instance, task and run.
Stopping a task removes its container at once (closing the pane hangs up
the engine's client, which leaves a Podman container running); the
20-second sweep removes any other whose run has ended.

A start that cannot do any of this fails with the reason (no engine, a
workspace that contains Delta Agent's data directory, the wrapper not first on
`PATH`); it never runs the agent on the host instead. A custom `image` must
put the agent's binary on `PATH`, and `/bin/sh` and `socat` for the relay to
the run's gateway: without socat an allowlist start fails, and on `full` the
agent works without Delta Agent's API.

### Git on your machine

Delta Agent runs Git on your machine for a task in a container: to show its
changes, and to commit, merge and push. That Git trusts nothing the container
could have changed:

- None of the repository's hooks run, nor hooks set in your own Git
  configuration. Git LFS's hooks do. Most hooks run files of the repository,
  which the agent writes. What a hook guards, such as tests before a push,
  belongs in a project check, which runs in a container.
- A filter or other program that `.git/config` named before the first task keeps
  working when it lies outside the repository and the tasks' folders. One that is
  added later stops Git there with a message, until you confirm it: see
  [A folder's Git repository was changed](/docs/user/troubleshooting.md#a-folders-git-repository-was-changed).

**Your own Git is not covered.** It trusts the repository's `.git`, which a
container can write in. `.git/config` itself is read-only there, but commands
such as `git config` and `git push -u` replace that file, and a container that is
running at that moment can then write the new one until the task's next run.
Delta Agent cannot restore the protection of a running container. It looks every
20 seconds and puts a warning on the task, and a line in its conversation, when:

| Warning | What to do |
| --- | --- |
| The container can write `.git/config` | Stop the task and retry it: the new container has the file read-only again. |
| The configuration may run a program, by a setting that was not there before the repository's first task | Remove the settings it names with a text editor. Did you add one yourself? See [A folder's Git repository was changed](/docs/user/troubleshooting.md#a-folders-git-repository-was-changed). |
| The folder's `.git` no longer leads to its own repository | Use no Git there before you know what changed it. |

A warning comes after the change, so it does not protect a command you run in the
meantime. Change the configuration when no task runs there. To look at the
settings, use `git --no-pager config --local --list`: without `--no-pager`, Git
starts the pager that the same file can name.

### Container networks

`network` decides what a task's container reaches:

| `network` | The internet | This machine's services | Delta Agent's API |
| --- | --- | --- | --- |
| `full` (default) | everything | no on Linux; its loopback under Docker Desktop or a Podman machine | through the run's gateway |
| `allowlist` | only the agent's model API and `allow` | no | through the run's gateway |
| `host` (Linux) | everything | everything | directly, as on the host |

In a project with the [sandbox](/docs/user/concepts/permissions.md#the-sandbox-of-a-project)
on, the project decides instead of `network`: its tasks go through the gateway,
with the project's hosts added to `allow`, or use a direct network.

**The run's gateway.** On `full` and `allowlist` every run gets a small HTTP
server of its own on a Unix socket in `<data dir>/container/gw/<run id>/`
(in `$XDG_RUNTIME_DIR/platform-gw/` when the data directory's path is too
long for a socket). That folder is mounted read-only at `/run/platform` in
the container, and before the agent starts a `socat` relay listens on the
container's own `127.0.0.1:28789` and forwards there. `DELTA_AGENT_URL` names
that address, so the agent's `curl "$DELTA_AGENT_URL/api/…"` works unchanged.
The gateway takes the run's own token and nothing else: your operator token
and cookie are dropped, a request without a run token (but `/api/health`)
gets 401, another task's token 403, and the human gates stay shut. Secrets
are read through it as on the host. A server restart keeps the agents
running; the new server reopens the gateway of every live run, and the
folder goes once the run has ended.

**Engines in a VM.** Docker Desktop (macOS, Windows, and Docker Desktop for
Linux) and a Podman machine run containers in a virtual machine, which a
Unix socket mounted from your machine does not reach. Off Linux, and on
Linux when the engine reports another kernel than this machine's, the
gateway therefore listens on a TCP port of its own on `127.0.0.1` instead
(kept in the gateway's folder, so a restarted server listens there again),
and a relay container, `platform-gw-<run id>`, serves the socket in a volume
of the same name and forwards each connection to that port through
`host.docker.internal` (Docker) or `host.containers.internal` (Podman), which
the engine forwards to your machine's loopback. The task's container mounts
that volume at `/run/platform` and is otherwise unchanged: `DELTA_AGENT_URL` is
the same, and on `allowlist` it still has no network of its own, since only
the relay container, running Delta Agent's own `socat`, reaches your machine.
The relay runs from the instance's image (Delta Agent's own, or `[container]
image`), whatever the project's, as the container's root without
capabilities; the 20-second sweep starts a live run's relay again when it is
gone and removes the relay and its volume once the run has ended. Every
start on such an engine probes its own relay.

The same forwarding lets a container on `full` reach every service on your
machine's loopback, Delta Agent's own listener included, and a listener on a
non-loopback address (`addr = "0.0.0.0:8789"`) is reached through the
engine's gateway address under any engine. When that listener takes no token
an agent could drive Delta Agent as you, past its container and its run token,
so a container start on `full` is then refused with the reason: set
`[server] token` (or `token_sha256`), or use `network = "allowlist"`.

**The allowlist network.** With `network = "allowlist"` the container runs
with `--network none`: no route out, no DNS, nothing but its own loopback.
The gateway is then also its HTTP proxy (`HTTP_PROXY`, `HTTPS_PROXY` and
`ALL_PROXY` are set, in both cases, with `NO_PROXY` for the gateway itself;
`NODE_USE_ENV_PROXY=1` makes Node's own `fetch` use it, and
`CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1` stops Claude Code's telemetry
and update checks). It connects only to

- the agent's model API and sign-in hosts: Claude `api.anthropic.com`,
  `console.anthropic.com`, `platform.claude.com`, `claude.ai`; Codex
  `api.openai.com`, `chatgpt.com`, `auth.openai.com`; both also `opencode.ai`
  for OpenCode Go's models; OpenCode `opencode.ai`
  and its subdomains, `models.dev`, `openrouter.ai`, `api.mistral.ai`,
  `generativelanguage.googleapis.com`,
  Anthropic's and OpenAI's API hosts, and Claude's sign-in hosts for Claude
  Agent; Antigravity CLI Google's sign-in hosts (`accounts.google.com`,
  `oauth2.googleapis.com`, `sts.googleapis.com`), `antigravity.google`,
  `generativelanguage.googleapis.com`, and its `businessaicode`, `aiplatform`,
  `discoveryengine`, `cloudcode-pa`, `aicode` and `www.googleapis.com` API
  hosts. A custom agent has none: list its API
  in `allow`, and the hosts of the MCP connections it uses;
- the hosts in `allow`:

```toml
[container]
enabled = true
network = "allowlist"
allow = ["github.com", "*.githubusercontent.com", "registry.npmjs.org", "pypi.org", "files.pythonhosted.org"]
```

An entry is a host name (`github.com`, exactly that host), a wildcard
(`*.githubusercontent.com`, its subdomains but not itself) or an IP address,
on ports 80 and 443 unless it names one (`git.example.com:8443`). The proxy
resolves the name itself and never connects to a loopback, link-local,
multicast or this machine's own address, whatever the name resolves to, so
an allowed name cannot reach Delta Agent's main listener, a service on your
machine or a cloud metadata endpoint. Anything else is refused with HTTP 403
(`X-Platform-Egress: blocked`), and each refused host shows up once in the
task's conversation, so you can see what to add. What it cannot carry:

- git over SSH (use https remotes; the container home has no SSH keys
  anyway), and any tool that ignores the proxy variables;
- the network of commands inside Claude's or Codex's own command sandbox
  (Sandboxed; Codex in most modes), which those sandboxes cut or route
  themselves and may not pass through the proxy;
- `delta-agent container login`, which runs outside a task, on the engine's
  network (the host's on Linux; off Linux the container runs in a VM, which
  a browser sign-in cannot call back to, so Codex signs in with a device code
  there, and OpenCode needs an API key or its headless method).

Project checks and Delta Agent's one-shot containers (`opencode api`, probes)
on the allowlist network share one proxy-only gateway that lets through
every configured agent's model API and `allow`. Before an agent is typed, a
probe container like the run's proves that `socat` runs and the gateway
answers an HTTP request on the socket (cached for five minutes, except on an
engine in a VM, where each run's own relay is probed); when it does not, an
allowlist start fails with the reason, and a `full` start goes ahead without
the API and says so in the conversation.

### Project images (devcontainers)

`[container] image` (or the built-in image) is the **default image**. Each
project chooses its own in Project settings → Container image (shown while
container isolation is on), stored as `container_image_source`:

| Choice | Image |
| --- | --- |
| Repository's devcontainer (`auto`, the default) | the image `.devcontainer/devcontainer.json` names, builds or takes from its Docker Compose service, with its features and the agents added; the default image when the repository has none |
| Default image (`default`) | the default image, whatever the repository holds |
| An image you name (`image`) | that image, for example `golang:1.23-bookworm`, with the agents added |

Delta Agent looks for `.devcontainer/devcontainer.json`, then
`.devcontainer.json`, then a single `.devcontainer/<name>/devcontainer.json`
in the project's folder (several are not guessed between). It reads the part
that makes an image:

- `image`, or `build.dockerfile` (`dockerFile`) with `build.context`
  (`context`), `build.args` and `build.target`. A Dockerfile and its context
  must be inside the project folder; absolute paths, `${…}` variables in
  paths and `..` out of the folder are refused, and arguments that use
  variables are left out.
- or, for a Docker Compose definition, `dockerComposeFile` and `service`:
  the service's `image`, or its `build` (context, `dockerfile`, `args`,
  `target`), read from the compose files in order, later files overriding
  earlier ones, with paths relative to the first file. Only that service is
  used: the other services are not started, and the service's `ports`,
  `volumes`, `command`, `privileged`, networks and other run options are
  ignored. Its `environment` goes into the image under the definition's own
  variables. The files are read, never run through `docker compose`, so
  nothing from your shell's environment is interpolated: `${NAME:-default}`
  takes its default, an argument or variable that needs a value from the
  environment is left out, and an image or path that needs one fails the
  definition. A service that `extends` another, builds from
  `dockerfile_inline` or a remote context cannot be built; the project runs in
  the default image and the settings say why.
- `features`, installed on that image as the Dev Containers CLI installs them
  (see below).
- `containerEnv` and `remoteEnv`, set in the image. `${containerEnv:NAME}` is
  substituted (`"PATH": "${containerEnv:PATH}:/opt/tools"` works); a variable
  using `${localEnv:…}` or a workspace folder is left out.

The rest is reported, not used. Lifecycle commands such as
`postCreateCommand` do not run, and `runArgs`, `mounts`, `privileged`,
`capAdd`, `securityOpt` and `build.options` are ignored: Delta Agent starts every
task container the way described above, whatever a definition in the
repository (which an agent can edit) asks for. The agent runs as your uid,
not `remoteUser`: the layer renumbers `remoteUser` to your uid, chowns its
files to you, and gives you its groups (see **The agent's user** below). A
definition that is broken (invalid JSON or YAML, a
missing Dockerfile, compose file or service, a path outside the project, a
feature reference Delta Agent cannot fetch) fails the project's task starts and
checks with the reason until it is fixed or another choice is saved; it never
silently runs them in an image without the project's toolchain.

**Features.** Each entry of `features` is an OCI reference
(`ghcr.io/devcontainers/features/go:1`, by tag or `@sha256:` digest), an
`https://` URL of a feature tarball, or a `./folder` in the repository; its
value is `{}` (or `true`) for the defaults, a version string, or an object of
options, and `false` leaves it out. Delta Agent's server downloads each feature
itself, over https only and never from this machine's loopback or link-local
addresses, asking the registry anonymously unless a registry login reaches
the project (see below). It checks
the manifest and the layer against their sha256 digests and, when the
repository has a `devcontainer-lock.json` next to the definition, against
the digests the lockfile pins (`resolved`, `integrity`); a download that does
not match fails the build. Features a feature `dependsOn` are fetched too.
The engine's build then runs each feature's `install.sh` as root, in a build
container on the project's image, never on the host: a stage tagged
`delta-agent-project-features:<hash>` of that image, the features, their
options and pins, with the agent layer on top. Features install in
`dependsOn` and `installsAfter` order (`overrideFeatureInstallOrder` first
within a round), each with its options as environment variables (`version`
becomes `VERSION`) and `_REMOTE_USER` and `_CONTAINER_USER` (the
definition's `remoteUser` and `containerUser`, else the base image's
`devcontainer.metadata` label or user, else `root`) with their homes; a
feature's `containerEnv` (the Go feature's `GOROOT` and `PATH`) stays in the
image. What a feature asks of the running container (`privileged`,
`capAdd`, `securityOpt`, `mounts`, an `entrypoint`, lifecycle
commands) is not given, and the project settings say so once the image is
built. The image records each feature's version and the digest it came from
(label `dev.platform.features`), which the settings and `delta-agent doctor`
show. A tag such as `:1` is resolved when the stage is built; a newer release
is taken in with `delta-agent container build --project P --pull`, or at once
by pinning it in `devcontainer-lock.json`, whose changes, like a changed
feature list or option, build a new image at the next start. A feature
installs for `_REMOTE_USER` and gives it a group of its own for the folders
it shares (the Go feature's `GOPATH`, `/go`, is `root:golang` or
`vscode:golang`, mode 2775); the agent is in that group (see **The agent's
user** below), so `go mod download` fills the module cache there. A folder a
feature gives only to `_REMOTE_USER`'s own uid (its home, or a directory it
chowns to that uid) is renumbered and chowned to the agent's uid too, so the
agent can write it.

**Private features.** A feature on a registry that wants a login (a private
GitHub package on `ghcr.io`, a company registry) installs with a **registry
login**: Settings → Registry logins, one per registry host (and port), with a
username and a password or token (for `ghcr.io`, a token that may read
packages), shared with every project or only the ones you pick. The password
is stored sealed with the secrets key and is write-only: the API and the page
never show it again. Delta Agent's server uses it only for its own feature
downloads, only for a project the login reaches, and only to answer that
registry's own challenge: Basic credentials to the https token service the
registry names (as Docker does), or to the registry itself when it asks for
Basic credentials on every request. A login for one registry is never sent to
another, nor to the host a blob is redirected to. It never reaches an agent,
a task's context, the engine's arguments, the build context or the image, the
build log (which says only which username was used) or the timeline (which
records the registry and who it is shared with). A public feature on the
same registry is fetched as before. Without a login, a registry that refuses
says so in the failed start: "a private feature needs a registry login for
ghcr.io". While the secrets key is locked (`token_sha256` before your first
request after a restart) a build that needs the login fails with that reason;
features that need none still install. `delta-agent container build --project
P` uses the logins too, opening the key as the server does on its own (with
`[server] token` or auth off).

**Private base images.** The same logins pull base images: a definition's
`image`, a Compose service's image, an image the project names, the images a
devcontainer's Dockerfile names in `FROM` (and `COPY --from`), and a
configured `[container] image` (with a login shared with every project).
When a login for the image's registry reaches the project, Delta Agent hands it
to the engine for that one pull: Docker gets it in the `X-Registry-Auth`
header of one request to its own API on the daemon's unix socket (the
endpoint `docker context inspect` reports for the server), as the `docker`
CLI sends it, so it is written to no file; Podman gets it in an auth file
holding only that registry, owner-only in a private folder under the data
directory, passed as `podman pull --authfile` and removed when the pull
ends. Neither engine keeps it, and it never reaches the engine's arguments,
the build context, the image, the build log (which names the username) or
the timeline. A Dockerfile build pulls its `FROM` images itself with the
engine's own login, so Delta Agent pulls the ones that have a stored login
first and the build finds them; `--pull` then pulls the build's other bases
first too and builds without `--pull`, which would ask the registry again
without the login. The `FROM` images are read from the Dockerfile with its
global `ARG`s and the build arguments put in; one that still holds a
variable after that is left to the build. A Docker Hub login is stored as
`docker.io` (`index.docker.io` and `registry-1.docker.io` also match).
Without a stored login the engine pulls with its own, as before: `docker
login <registry>` or `podman login <registry>` as the user the server runs
as. A login that cannot be looked up (the secrets key locked) or given to
the engine (a Docker endpoint that is not a unix socket: `ssh://`, `tcp://`)
leaves the pull to the engine's own login too, and the reason is added if
the registry refuses. A refused pull or build says what to do: "the image
needs a login for registry.example.com (or is not there): add a registry
login for registry.example.com under Settings, Registry logins, or sign the
engine in as operator, the user the server runs as: docker login
registry.example.com", or that the registry refused the stored login of a
username.

The **agent layer** copies Node and the four CLIs out of the built-in image
into `/opt/delta-agent` and puts small launchers for `claude`, `codex`,
`opencode` and `agy` first on `PATH`, so every project runs the same agent releases
and the image's own `node` stays as the project has it. It adds git,
bubblewrap and socat with the image's package manager (apt, dnf, microdnf,
yum or zypper) when they are missing, writes the agent's user (below),
resets the entrypoint, and runs as root like the built-in image (the
container still runs as your uid). The image needs glibc: Alpine and other
musl-based images fail the build with that reason. The result is tagged
`delta-agent-project:<hash>` of the layer's Dockerfile, so identical
definitions share one image and a changed one builds a new image at the
next start; the built-in image is built first when missing. A Dockerfile build is tagged
`delta-agent-project-base:<hash>` of the Dockerfile (and its
`.dockerignore`), its path, the context's place and files, the arguments and
the target. A project image records the built-in image it took
its agents from: after `delta-agent container build --pull`, each project image
is rebuilt (layer only) when its next task starts.

**The agent's user.** The agent runs as your uid, but a project image is
made for another user: the definition's `remoteUser`, else the `remoteUser`
its base image's `devcontainer.metadata` label names, else its container
user (the definition's `containerUser`, else the label's, else the image's
own user, else root). That is the user its features installed for; for an
image the project names, the label's user or the image's own. The agent
layer gives your uid that user's identity and groups, as the Dev Containers
CLI's `updateRemoteUserUID` keeps them when it gives `remoteUser` your uid.
When that user has another uid, the layer renumbers its `/etc/passwd` entry
to your uid and gid, keeping its name and shell, and chowns the files it
owned, anywhere in the image, to your uid; its old primary group becomes a
supplementary group of yours, as do the groups the image's user was in. In
`/etc/passwd` your uid has your gid as its primary group and the container
home as its home (the same folder as `$HOME`, so ssh and `getent` find it
too), keeping the name the image gives that uid (`vscode`, when that is your
uid), else the renumbered user's name, else your user name, else `agent`.
In `/etc/group` it is a member of every group the image's user is in, that
user's old primary group included, and of the group your uid had in the
image. Root is put in the same groups, since the agent is root under a
rootless Docker; there the agent is the container's root, so the files the
image's user owned are chowned to uid 0 instead. Task containers, check
containers and `delta-agent container shell` of such an image run as
`--user <uid>` without a group, so the engine gives the process those groups;
a rootful Docker mounts no generated `passwd` or `group` over a layered image,
so the image's own group names show there too. Docker and Podman ignore the
image's groups when `--user` names a group too, as it does for every other
image. So the agent writes a folder the image's user reaches through a group
and one only that user's uid could write (its home, or a feature folder at
755), and what it writes in your checkout is yours, with your group, as
before. The agent's `$HOME` is still the container home, not that user's.

The files are rewritten by awk in Delta Agent's built-in image, from copies of
the project image's, and copied back as the image's last change, so no tool
of the project image touches them. Before that copy, the layer chowns the
files the old uid owned to the agent's uid, and no `RUN` follows the copy.
A definition (which an agent can edit)
decides which groups its own user is in, but not the agent's primary group,
nor anything about how the container runs: your uid's entry is the first
line of `/etc/passwd`, so the engine reads it whatever lines follow, and the
agent is never put in root's group (gid 0), nor in a group whose id an
engine would misread as 0 (an id that is not a plain number, or one that
wraps to 0 in 32 bits): it is taken out of every member list and put back
only into groups with a plain positive id. A server that runs as root, and
the built-in and `[container] image` images, keep the image's users as they
are and run as `uid:gid`. Since the image names your uid itself, a rootful
Docker mounts none of Delta Agent's generated `passwd` and `group` files over
its own, so `id` and `ls -l` show the image's group names (`golang`) under
both engines. The container home is part of the image's tag: changing
`[container] home` builds the layer again.

A devcontainer's Dockerfile is never built from the project folder itself:
Delta Agent first copies its context into `<data dir>/container/build/`,
holding the files git lists (committed, staged and untracked, but not
ignored; every file outside a git checkout), at most 100,000 files and 4 GiB.
The copy goes through an `os.Root` on both sides, so a symlink an agent
planted (even one that replaces the context folder while the copy runs)
cannot bring a file from outside the project into an image, and symlinks
stay symlinks. A context that holds Delta Agent's data directory or database is
refused.

The base tag covers the files the Dockerfile can copy too, so changing one
builds a new image at the next start. In a git checkout that is git's record
of the context (`git ls-files -s`) plus the files changed or added since
(modified and untracked, not ignored), hashed as git hashes them, so a file
that was only touched changes nothing; outside git it is each file's path,
size and modification time. To fetch a newer base image or feature release,
rebuild by hand:

```bash
delta-agent container build --project atlas-api          # base, features and layer, with the cache
delta-agent container build --project atlas-api --pull   # newest base image and features, no cache
delta-agent container shell --project atlas-api          # a shell in the project's image
```

`--project` takes a project's id, name or folder. The run's timeline names
the image and where it came from (`run.starting` carries `image`,
`image_source` and `devcontainer`; `container.image_build` the base, the
compose service, the features and the log), and a build has 60 minutes.
Project checks run in the same image as the task's agent. `delta-agent doctor`
lists each project that runs in its own image (ready, or built at the next
start), with its compose service, the features it installed (version and
digest) and what of its devcontainer is not used, and
`GET /api/projects/{id}/container-image` reports the same.

**Project checks run in a container too.** A check such as `make test` or
`npm test` runs a Makefile or `package.json` script the agent could just have
written, and checks start on their own when a turn settles into review; on the
host that would be the agent's code running outside its container with no
human action. With `[container]` on, each check therefore runs as
`<engine> run --rm --init <image> /bin/sh -c '<command>'`, in a container like
the task's: the check's folder and the git folder mounted at their own paths
(`hooks` and `config` read-only), the container home as `$HOME`, the same
image, network, `[task_scope]` memory limits, `cpus`, user mapping and no
capabilities. It gets the terminal and locale variables by name, never the
run's own environment (`DELTA_AGENT_TOKEN`, connection values), and has no
terminal. Its container is named `delta-agent-check-<check run id>` and labelled
with the instance, task and check; a timeout, a cancel or a stop terminates
the engine's client and then removes the container by name, and the sweep
removes any check container a crash left behind. A check that cannot start
there (no engine, an image that will not build, a workspace holding
Delta Agent's state) fails with the reason; it never runs on the host instead.
The check's tools must be in the image, as the agent's are: the built-in one
has git, make, Node and Python but no Go or Rust toolchain, so a `make test`
that needs `go` fails there until the project's devcontainer or its own image
provides it ([Project images](/docs/user/guides/container-isolation.md#project-images-devcontainers)).
A check of a task in a project's sandbox gets that task's hosts, limits and access
instead, and a home folder without sign-ins; see
[The sandbox of a project](/docs/user/concepts/permissions.md#the-sandbox-of-a-project).

**Permission modes in a container.** This is about projects that do not run in
[Delta Agent's sandbox](/docs/user/concepts/permissions.md#the-sandbox-of-a-project);
there the container itself holds the mode, and none of what follows applies.
The container is not a substitute for the agents' own sandboxes: on the `full` network it still reaches the
internet, and the container home (every agent's sign-in and settings) and the
repository's git folder are writable in it. So Sandboxed keeps its meaning:
Claude's sandbox (Sandboxed) and Codex's (every mode but Full auto: Codex
sandboxes with bubblewrap in Read only, Ask first, Auto-edit and Sandboxed,
and by default in Agent's own settings) run inside the container, and their
commands are confined to the workspace with no network, as on the host.

bubblewrap needs to create namespaces and mount a fresh `/proc`, which a
container refuses by default. For those runs only, Delta Agent therefore starts
the container with

- a seccomp profile (`<data dir>/container/sandbox-seccomp.json`) in place of
  the engine's default. It allows every system call but the ones the
  engines' defaults refuse an unprivileged container without needing a
  capability (the kernel key ring, BPF, perf events, userfaultfd, io_uring,
  file handles, kcmp, syslog), plus module loading, kexec, clocks, swap and
  quotas. What it allows beyond the default is creating namespaces and
  mounting inside them;
- `/proc` unmasked (`--security-opt systempaths=unconfined` on Docker,
  `unmask=ALL` on Podman);
- on a rootless Docker only, `--cap-add SETFCAP`: the agent is the
  container's root there, and since Linux 5.12 mapping uid 0 into a new user
  namespace takes that capability, so bubblewrap fails with "setting up uid
  map: Operation not permitted" without it. It belongs to the engine's user
  namespace, whose root is you; file capabilities set with it mean nothing on
  the host, and `no-new-privileges` keeps the agent from gaining any;

and nothing else changes: still no other capability, `no-new-privileges`,
the same mounts, user and network. Claude with any other mode, Codex in Full
auto, OpenCode and Antigravity CLI keep the engine's defaults. Before such an agent is typed, a
probe container with the same options runs bubblewrap as Claude does (or
`codex sandbox -- true`); when it fails, the start fails with bubblewrap's
message instead of the agent starting and then failing every command. A
custom `image` needs `bubblewrap` and `socat` for Sandboxed Claude tasks
(the built-in one has them; Codex brings its own bubblewrap). The kernel must
allow unprivileged user namespaces, as Claude's sandbox needs on the host
too; a host policy that restricts them (AppArmor on recent Ubuntu, for
instance) can still refuse it inside a container, and `delta-agent doctor` says
so. This was verified on Linux with a rootful and a rootless Docker and a
rootless Podman. What each engine was checked with is recorded
in [`docs/notes/container-engines.md`](/docs/notes/container-engines.md).

`delta-agent doctor` checks the engine and the image, which image each project
runs in, which agents are signed in, that the engine shows up under the
agent's name (Linux), and runs the
isolation probe inside a container: your home files, `~/.ssh`, Delta Agent's
database and secrets key, and every container engine socket must be out of
reach. It also runs bubblewrap in a container started for an agent sandbox,
and warns when Sandboxed Claude tasks and sandboxing Codex tasks would fail
at start. On `full` and `allowlist` it starts a gateway of its own (on an
engine in a VM with a relay container and volume, as a run's, and says so)
and, from a container on the configured network, calls the API through the
relay with and without a run token; on `allowlist` it also checks that an
allowed host is reached through the proxy while a host off the list and this
machine's loopback are refused, and that a direct connection and a DNS
lookup fail. On `full` it warns when a container would reach Delta Agent's own
listener without a token, which refuses every container start. Merges still run git on the host, on files the agent wrote (see
[Git on your machine](#git-on-your-machine)); project checks do not (see above).
