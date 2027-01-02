# Container engines: what was verified where

`[container]` was first tested live only with a rootful
Docker on Linux. This note records each engine's live results, what had to
change for it, and how to repeat the check. Re-run it after a change to
`internal/container` or `internal/orchestrator/container*.go`, and after an
engine upgrade.

The full turn is `scripts/smoke.sh claude` with `SMOKE_RESUME=1` on the
built-in host. It runs the real Claude Code CLI in the task's container. The
"stub model" column ran it against `scripts/stub-model-api.py` instead of
Anthropic's API, with no Claude sign-in (see "Full turn with a stub model
API" below for what that leaves out).

| Engine | `delta-agent doctor` | Full turn, stub model | Full turn, signed in | Private base image |
| --- | --- | --- | --- | --- |
| Rootful Docker 29.10.1, Linux | OK | PASS, 2 runs, 2026-12-12 | not run; it had a dummy key only (no reply, no resume) | PASS, 2026-12-12 (engine API on `/var/run/docker.sock`, legacy builder) |
| Rootless Docker 29.10.1, Linux | OK after three fixes (below), 2026-12-09 | PASS, 3 runs, 2026-12-12 | not run | PASS, 2026-12-12 (`DOCKER_HOST` at the rootless socket) |
| Podman 6.2.1 (rootless), Linux | OK, 2026-12-10; also through Podman's `docker` shim | PASS, 3 runs, 2026-12-12 | not run | PASS, 2026-12-12 (`--authfile`) |
| Docker Desktop, macOS | not run: no Mac; see the runbook below | not run | not run | not run |

## How to repeat it

1. A config with `[container] enabled = true`, its own `home`, and
   `runtime = "docker"` or `"podman"` when both are installed (Delta Agent takes
   Podman first otherwise).
2. `delta-agent container build --config …` and
   `delta-agent container login --config … claude` (sign in, then `/exit`; the
   flags go before the agent). For the stub model instead of a sign-in, set
   the home up as in "Full turn with a stub model API" below.
3. `delta-agent doctor --config …`: every `container` line should be OK; the sign-in
   lines of agents you did not sign in stay WARN.
4. The full turn: trust dialog, a reply, stop (the container must be gone),
   retry (resumes the same agent session in a new container) and a reply in
   the resumed session:

   ```bash
   SMOKE_BACKEND=direct SMOKE_CONTAINER_HOME=<home> SMOKE_CONTAINER_RUNTIME=docker SMOKE_RESUME=1 scripts/smoke.sh claude
   ```

   Off Linux leave out `SMOKE_BACKEND=direct` (the built-in host is Linux
   only). The engine's own variables (`DOCKER_HOST`, …) are inherited.

## Private base images

`CONTAINER_LIVE=<docker|podman> go test -run TestLivePrivateBaseImage ./internal/container`
(with `DOCKER_HOST` at the rootless socket for rootless Docker) serves
`debian:bookworm-slim`, saved from the engine, as `acme/base:1` from a
registry on `127.0.0.1` that grants a Bearer token only to a login, and
builds a named image and a devcontainer Dockerfile `FROM` it, once more with
`--pull`. On each engine: without a stored login the start fails with
"the image needs a login for 127.0.0.1:<port> (or is not there): add a
registry login … or sign the engine in as operator, the user the server runs as:
docker login 127.0.0.1:<port>"; with one both build and run; the login went
to the token service only; afterwards a pull without it is refused again
(the engine kept nothing), `~/.docker/config.json` and Podman's auth files
are unchanged, the scratch folder is empty, and neither the build log nor
the images' history, configuration or files hold the password. Not covered
here: BuildKit (buildx is not installed on this machine, so Docker used the
legacy builder), a Docker endpoint that is not a unix socket, and a `FROM
--platform` other than the engine's own.

## Full turn with a stub model API

Run on 2026-12-12, on the same machine and engines as below, with
a development build of that date and the built-in image `delta-agent:2d065e4c4144`
(Claude Code 2.1.337); one more Podman run passed after merging main, with
a newer built-in image `delta-agent:7c89b4c7f7c3` and held sign-ins
(none held). The run had no Claude sign-in in the test container
home, so Claude Code talked to `scripts/stub-model-api.py`, a stand-in for
the Messages API that answers "OK", or, when asked to repeat its previous
reply, the last assistant text in the request's own history (NO-HISTORY when
there is none).

The test home needs two files of its own (Delta Agent adds `.gitconfig`):

- `.claude/settings.json`: `"apiKeyHelper": "echo sk-ant-stub"` and `env`
  with `ANTHROPIC_BASE_URL=http://172.31.0.1:18960` and
  `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`.
- `.claude.json`: `"hasCompletedOnboarding": true`.

With those, Claude Code went straight to the folder-trust dialog. The stub
must listen on a host address that the engine's bridge network reaches. The
`full` network does not reach the host's loopback, and on rootless Docker
`172.17.0.1` is the daemon's own bridge inside its namespace (refused), so the
run used another bridge address of the host (`172.31.0.1`), which rootless
Docker, Podman (pasta) and rootful Docker containers all reached.

Each run passed every step of `smoke.sh`: the trust dialog was answered
through the API, the brief reached the agent and the reply "OK" came back
through the container home's transcript. Stop removed the container within
0 to 1 s. Retry started a new container that resumed the same agent session
(`resumed=true`, same session id), and the follow-up got its reply in the
resumed session. The stub's request log shows that each follow-up carried the
first turn (4 messages, answered from history), so the resumed CLI really had
the session. The containers ran on the intended engine: `docker events` on
the rootless socket lists every rootless run's `platform-run_…` container,
`podman events` the Podman ones, and events recorded live on both Docker
sockets during a rootful run show its two containers created and destroyed on
the rootful daemon and nothing on the rootless one.

| Engine | Runs | Trust answer to brief delivered | Container gone after stop |
| --- | --- | --- | --- |
| Rootless Docker (`DOCKER_HOST` at the rootless socket) | 3 (one on a second fresh home) | 62 s once, then 2 s and 2 s | 0–1 s |
| Podman 6.2.1 | 3 (one on the merged tree below) | 2 s | 0 s |
| Rootful Docker (`DOCKER_HOST` unset) | 2 | 2 s | 0–1 s |

The first rootless Docker run, the first task in that container home, held
its brief for 62 s after the trust answer (answer at 09:37:31 UTC,
`agent.initial_prompt` at 09:38:33); the agent then replied at once. Its
server log was not kept, and the wait did not come back in the seven runs
after it, including one on a second fresh home. smoke.sh removes the server
log of a run that passes, so copy it out during the run if the wait shows
again.

What the stub leaves untested: Claude Code's sign-in inside the container and
its OAuth token refresh, the container's egress to `api.anthropic.com`, and a
real model following the brief. A signed-in run is still to do, with
`delta-agent container login` or with a sign-in Delta Agent holds (a
`claude setup-token` token or an API key, which reaches the container without
a container login).

## The agent's groups in a project image

Run on 2026-12-12 with rootful Docker 29.10.1 (legacy builder) and rootless
Podman 6.2.1, operator uid and gid 1000. Both engines give a container
supplementary groups from the image's `/etc/group` only when `--user` names
no group: `--user 1000:1000` (and Podman's keep-id, which sets the same)
ran as `groups=1000`, `--user 1000` as `groups=1000,999`. On Docker the
image's files decide even when Delta Agent's `passwd` and `group` are mounted
over them, since the daemon reads the image's own layers.

`CONTAINER_LIVE=docker` and `CONTAINER_LIVE=podman go test -run
TestLiveDevcontainerImages -timeout 60m ./internal/container` passed (13 and
12 minutes). Each runs `go mod download` with a task container's run
options (`RunOptions`, `AgentGroups`) in two Go-feature images:

| Image | GOPATH | Agent's ids | `go mod download` |
| --- | --- | --- | --- |
| `debian:bookworm-slim` + Go feature (installed for root) | `root:golang` 2775 | `uid=1000 gid=1000 groups=1000 999` | fills `/go/pkg/mod` |
| a Dockerfile adding `dev` (uid 1500), `remoteUser: dev` + Go feature | `dev:golang` 2775 | `uid=1000 gid=1000 groups=1000 999 1500` | fills `/go/pkg/mod` |

A real task then ran on an isolated instance per engine (built-in host,
container home of its own, a project whose devcontainer is the first row's):
in the running task container, `/proc` showed the agent (Podman: the
`claude` process; Docker: the container's init, its parent) with `Uid 1000`,
`Gid 1000`, `Groups 999 1000`, and `go mod download` run with `exec` in that
container filled the module cache. Under Docker the group shows as a number
(`999`, `root:UNKNOWN` for `/go`) because Delta Agent's generated `group` file
is mounted (until the change described below); under Podman it is `golang`. The unit test
`TestUsersProgram` runs the passwd/group rewrite in the host's gawk, and
`USERS_AWK=<path to mawk>` runs it in the built-in image's mawk 1.3.4 (copied
out of the image), which passed too. Rootless Docker was not run:
its agent is the container's root, which the layer also puts in the image
user's groups.

### The remote user's own folders

Run on 2026-12-16 with rootful Docker 29.10.1 (legacy builder), rootless
Docker 29.10.1 (`DOCKER_HOST=unix:///run/user/1000/docker.sock`) and rootless
Podman 6.2.1, operator uid and gid 1000. Each built a devcontainer whose
Dockerfile added `dev` (uid 1500) with `remoteUser: dev` and a local feature
that gave `/opt/feature-only` (755) and `/opt/feature-only/data` (644) to
`_REMOTE_USER` only, with no group write:

```bash
CONTAINER_LIVE=docker go test -count=1 -run 'TestLiveDevcontainerImages/remote_user' ./internal/container
CONTAINER_LIVE=podman go test -count=1 -run 'TestLiveDevcontainerImages/remote_user' ./internal/container
DOCKER_HOST=unix:///run/user/1000/docker.sock CONTAINER_LIVE=docker \
  go test -count=1 -run 'TestLiveDevcontainerImages/remote_user' ./internal/container
```

All three passed. The agent layer renumbered `dev` to the operator's uid and
gid (`1000`) and chowned the files it owned to the agent's uid: under rootful
Docker and Podman the folder became `1000:0:755`, the agent ran as
`uid=1000 gid=1000 groups=1000 1500`, and wrote a file and appended to the
existing one. Under rootless Docker the agent is the container's root, so
`AgentRoot` chowned them to uid 0: `0:0:755`, agent `uid=0 gid=0 groups=0
1500`, and it wrote both too. `go feature for a user of its own` now expects
`/go`'s owner to be the agent's uid (1000 on rootful Docker and Podman; 0
under rootless Docker); it passed on rootful Docker (32 s) and Podman
(27 s) with the features image cached, and the `remote_user` runs above
exercise the same renumbering and chown on all three engines. The unit
tests cover the awk renumber and the rootless chown target. The chown uses
Delta Agent's own Node copied into the image (no `find` or `chown` of the
project image).

## The image's group names under rootful Docker

A container of a layered project image (`Spec.AgentGroups`)
mounts no generated `passwd` or `group` on a rootful Docker: the layer's
own entry names the uid, and it now carries the container home as its home
(`ImageRequest.Home`), which the generated file used to supply. Before, a
Podman container's entry had the image's home (`/` for a plain image) while
`$HOME` was the container home. Now both engines give the same home.

Run on 2026-12-16 with rootful Docker 29.10.1 (legacy builder) and rootless
Podman 6.2.1, operator uid and gid 1000. `CONTAINER_LIVE=docker` and
`CONTAINER_LIVE=podman go test -run TestLiveDevcontainerImages
./internal/container` passed (70 and 75 seconds, with the base and features
images already built). Both print the same output in the Go-feature image
(`debian:bookworm-slim` with the Go feature installed for root):

```
uid=1000(dev) gid=1000(dev) groups=1000(dev),999(golang)
root golang                                  # stat -c '%U %G' /go
dev:x:1000:1000:Delta Agent agent:<container home>:/bin/sh
HOME=<container home>
```

`go mod download` still fills `/go/pkg/mod` through the golang group, in
both Go-feature images. The home is part of the layer's tag, so changing
`[container] home` builds the layer again, and an existing project image is
built again once (the layer text changed), from the cached base and
features.

## A runner's container gateway

Run on 2026-12-12 on the same machine, with rootful Docker 29.10.1 and
rootless Podman 6.2.1, after `delta-agent container build` on each:

```bash
CONTAINER_LIVE=docker go test -run TestLiveRunnerContainer ./internal/runner
CONTAINER_LIVE=podman go test -run TestLiveRunnerContainer ./internal/runner
```

Each engine ran four cases: the `full` and `allowlist` networks, each on the
engine's own (socket) transport and on the relay transport of an engine in a
VM, forced as `DELTA_AGENT_CONTAINER_GATEWAY=relay` does, so the relay
container shares this machine's network and dials `127.0.0.1`. Each case
prepares the run's container as a runner does, admits the run's token,
runs the gateway probe (which starts the relay container on the relay
transport), then makes an API call from a container like the run's through
the relay and the gateway to a stand-in server, which saw the run's token.
On `allowlist` a request to `example.com` was refused, the refusal arrived
on the runner's event stream within the test's two seconds, and the gateway
call did not report it again. Removing the gateway left no relay container
or volume. All eight passed (4.5 s on Docker, 6.2 s on Podman).

The same test then ran on a real engine in a VM: a Podman machine on this
Linux machine (Podman 6.2.1, QEMU, Fedora 45 guest with kernel
7.2.11-300.fc45, `gvproxy` 0.9.1 from the gvisor-tap-vsock release, rootless
in the guest). The runner found the guest's kernel, took the relay
transport by itself (the test asserts it), and the relay container reached
the runner's gateway on this machine's loopback through
`host.containers.internal`, which gvproxy forwards (192.168.127.254). Both
cases passed (5.3 s) and left no container or volume in the guest:

```bash
podman machine init --cpus 2 --memory 3072 --disk-size 20 \
  -v /tmp/relay1-pm:/tmp/relay1-pm --now relay1
export CONTAINER_HOST=unix:///run/user/1000/podman/relay1-api.sock
delta-agent container build --config <a config with runtime = "podman">
TMPDIR=/tmp/relay1-pm CONTAINER_LIVE=podman go test -run TestLiveRunnerContainer ./internal/runner
```

On Linux `podman` uses a machine only when told to: `CONTAINER_HOST` (the
machine's API socket, as above) or `CONTAINER_CONNECTION`, which Delta Agent
passes on to the run wrapper (`container.EngineEnv`). A connection over SSH
failed here on a `known_hosts` entry Podman's SSH client cannot read
(`ssh-mldsa44-ed25519`); the API socket needs no SSH. The run's workspace and
container home are bind mounts, so they must be in a folder the machine
shares (here `/tmp/relay1-pm`, as `TMPDIR`; by default a Linux machine shares
`$HOME`, a Mac one `/Users`).

Not run: Docker Desktop (no Mac or Docker Desktop here), whose relay route
is `host.docker.internal`, and rootless Docker for the runner.

In process, `TestRunnerEgressReachesTimelineAtOnce` connects a real runner
over a real tunnel: a refused destination was on the run's timeline about
20 ms after the refusal.

## Rootless Docker (Linux)

Run on Arch Linux, kernel 7.3.6: Docker 29.10.1's static binaries with the
rootless extras, `dockerd-rootless.sh` as a user service (rootlesskit,
`gvisor-tap-vsock` network, `--detach-netns`, systemd cgroup driver with
`cpu memory pids` delegated), `DOCKER_HOST=unix:///run/user/1000/docker.sock`.

What works as designed:

- `Find` reports it rootless (`docker info` security options carry
  `name=rootless`); the agent runs as the container's root, which is the
  operator on the host: files it writes in the workspace and the container
  home are the operator's.
- The image builds (the legacy builder without buildx), the agent shows up
  under its own name through the engine link, and the isolation probe finds
  nothing reachable.
- `--memory 6G --memory-reservation 4G --memory-swap …` and `--cpus` land in
  the container's cgroup (`memory.max`, `memory.low`, `memory.swap.max`,
  `cpu.max`).
- The run gateway works: the relay reaches the mounted socket as the
  container's root.
- `--network host` shares the host's own network namespace with
  `--detach-netns` (the default since rootlesskit 2), so `network = "host"`
  and the browser callback of `delta-agent container login` reach the host's
  loopback. An older rootless Docker that runs its daemon inside rootlesskit's
  namespace would not.

What had to change:

1. **bubblewrap could not map the container's root.** Since Linux 5.12 a
   process may map uid 0 into a new user namespace only while it holds
   `CAP_SETFCAP` (`verify_root_map`). `--cap-drop ALL` removed it, so both
   sandbox probes failed with `bwrap: setting up uid map: Operation not
   permitted` (even `unshare -U -r` failed): Sandboxed Claude tasks and Codex
   in every mode but Full auto would not start. A bubblewrap run on a rootless
   Docker now keeps `CAP_SETFCAP` (`NestedSandboxOptions`); both probes pass
   and Codex's sandbox still refuses writes outside the workspace and the
   network.
2. **Claude refused Full auto as root:** "--dangerously-skip-permissions
   cannot be used with root/sudo privileges for security reasons" (Claude
   Code 2.1.337, also for `--permission-mode bypassPermissions`). Rootless
   Docker containers now get `IS_SANDBOX=1` (`containerEnv`).
3. **The pane could run the container on another engine.** `Find` asks the
   engine with the server's environment; the wrapper ran the engine with the
   pane's. Reproduced: a server with `DOCKER_HOST` pointing at the rootless
   daemon and a terminal host started without it put the task's container on
   the rootful daemon, with no `--user` (Delta Agent had found a rootless
   engine), so the agent ran as the host's real root with the workspace and
   container home mounted. The wrapper now sets each variable that chooses the
   engine as the server has it and unsets the others
   (`container.EngineEnv`), and never passes them into the container. The
   same setup then ran the container on the rootless daemon.

The doctor's isolation probe also warned "member of group root" inside a
rootless Docker container; that group is the operator's own there, and the
warning is now left out for that engine only (`containerRootRisks`).

## Podman (Linux)

Run on Arch Linux with the distribution's packages: Podman 6.2.1 rootless,
runc 1.6.0 as the OCI runtime, netavark and pasta, overlay storage, systemd
cgroup manager.

What works as designed, with no change:

- `Find` reports it rootless (`podman info`); `delta-agent doctor` is OK on
  every container line: image, agent-name check (`podman events` through a
  link named `claude`), isolation probe, both sandbox probes (bubblewrap as
  the operator's uid needs no capability) and the run gateway.
- `podman build -t … -` reads the Dockerfile from stdin. The image is
  tagged `localhost/delta-agent:…`, which `image inspect` and `run` find
  by the short tag.
- `--userns keep-id` runs the agent as uid 1000. The image's own user has
  that uid, so Podman adds no passwd entry and the name is `node`; `$HOME` is
  still the container home, and an operator with another uid gets an entry of
  its own. `--init` is Podman's catatonit.
- `--memory`, `--memory-reservation`, `--memory-swap` and `--cpus` land in
  the cgroup (`podman info` lists only `memory pids` as controllers, but
  `cpu` is delegated and `cpu.max` is set).
- A `docker` that is Podman's compatibility script (`podman-docker`'s body,
  which conflicts with the Docker package and was put on `PATH` by hand) is
  taken as Podman and run as `/usr/bin/podman`; doctor is the same through it.

What had to change:

- **Stop left the container running.** Closing the pane hangs up the
  engine's client, which ends a Docker container but not a Podman one: the
  agent went on working for 12 s after the task was stopped, until the
  sweep removed it (up to 20 s). `podman rm -f` also waits the container's
  stop timeout (10 s) for a process that ignores SIGTERM. Stop now removes
  its run's container at once (`removeRunContainer`), and `container.Remove`
  passes `--time 0` to Podman; the container was gone 0.37 s after stop.
- **The built-in image's base was a short name**. `FROM node:…`
  resolved only through the alias containers-common ships
  (`/usr/share/containers/registries.conf.d/00-shortnames.conf`); Arch
  configures no unqualified-search registries, so without that file Podman
  refused it: `short-name "node:24-bookworm-slim" did not resolve to an alias
  and no containers-registries.conf(5) was found`. The Dockerfile now says
  `FROM docker.io/library/node:…`, which both engines accept, and
  `TestBuiltinDockerfileNamesRegistry` keeps every `FROM` fully qualified.
  The change gave the image a new tag, so each instance builds it once more.
  Checked with Podman 6.2.1 and no short-name configuration at all: fresh
  `XDG_CONFIG_HOME`, `XDG_CACHE_HOME` (Podman's alias cache),
  `XDG_DATA_HOME` and `XDG_RUNTIME_DIR`, and `CONTAINERS_REGISTRIES_CONF`
  set to an empty file, which also keeps Podman from reading the drop-in
  folders. The old Dockerfile failed at `FROM`; `delta-agent container build`
  built the new one in 88 s, and Claude Code, Codex and OpenCode started in
  it.

## Delta Agent's own image

What the outer container has to allow before bubblewrap starts in it, measured
1 and 2 January 2027 with bubblewrap 0.12.0 and the exact options of the sandbox:

| Host and engine | As the engine starts it | Seccomp profile and `systempaths=unconfined` | With `apparmor=unconfined` too |
| --- | --- | --- | --- |
| Arch Linux, Docker 29.10.2 (no AppArmor) | no | yes | yes |
| Arch Linux, rootless Podman 6.2.1 | no | yes | yes |
| Ubuntu 24.04, Docker 29.1.3 | no | no | no |
| Ubuntu 24.04, Docker, `bwrap-userns-restrict` loaded on the host | not tried | no | yes |
| Ubuntu 24.04, rootless Podman 4.9.3 | not tried | yes | not tried |

The seccomp profile alone, `systempaths=unconfined` alone and
`--cap-add SYS_ADMIN` alone do not do it. `no-new-privileges` and
`--cap-drop ALL` can stay. In the loosened container, uid 1000 still cannot write
`/proc/sys/kernel/sysrq` or `/proc/sysrq-trigger`, or read `/proc/kcore`. So
`deploy/compose.sandbox.yaml` has those three settings. Not tried: a host with
SELinux.

## Docker Desktop (macOS)

Not run: no Mac was available. Checked on Linux in a container without host
networking, which is how Docker Desktop runs one (in a VM):

- Claude Code's sign-in offers "Browser didn't open? Use the URL below to sign
  in" and "Paste code here if prompted", which needs no callback into the
  container.
- Codex's browser sign-in sends the browser to
  `http://127.0.0.1:1455/auth/callback`, which on a Mac is the Mac, not the
  container, so it cannot finish. Off Linux, `delta-agent container login codex`
  now runs `codex login --device-auth`, which prints a link and a one-time
  code (checked with Codex 0.175.0 in the image). OpenCode's menu needs an API
  key or its headless method there.

### The project sandbox on a Mac

Not run: no Mac was available. On Linux the same test passes over the relay that
an engine in a VM needs (`DELTA_AGENT_CONTAINER_GATEWAY=relay`). There is no
bubblewrap on a Mac, so without an engine the start is refused and names Docker
Desktop and Podman.

What to run on a Mac, in a clone of the repository. It needs Go and Git, no
account and no sign-in; a stand-in plays the model. Everything it makes is in
`/var/tmp/da-live-*` and removed at the end.

1. Start the engine: open Docker Desktop, or `podman machine init && podman machine start`.
   `docker info` (or `podman info`) has to answer.
2. Save the Dockerfile in [sandbox-clis.md](sandbox-clis.md#the-escape-attempts)
   in an empty folder and build it there: `docker build -t sandbox-clis .`
3. Run the attempts, about three minutes. For Podman, write `podman` in both places:

   ```bash
   SANDBOX_LIVE_CLIS=1 CONTAINER_LIVE=docker CONTAINER_LIVE_IMAGE=sandbox-clis SANDBOX_LIVE_KEEP=/tmp/sandbox-mac \
     go test -count=1 -v -timeout 20m -run 'TestLiveSandboxEscapes|TestLiveRunnerWithoutSandbox' ./cmd/delta-agent 2>&1 | tee /tmp/sandbox-mac.log
   grep -E -- '--- (PASS|FAIL|SKIP)|ESCAPED' /tmp/sandbox-mac.log
   ```

   Expected: `--- PASS` for `docker/<agent>/<mode>` and `runner-docker/<agent>/<mode>`,
   32 in all, and for `TestLiveRunnerWithoutSandbox/bare`; `older` is skipped.
   `other-home:ESCAPED` in a line of a Claude task is right: Claude tasks without
   a held sign-in share a home. Any other `ESCAPED` is a hole: switch no project's
   sandbox on, and report it with the log.
4. Without an engine: quit Docker Desktop (or `podman machine stop`), run
   `go run ./cmd/delta-agent doctor`. With `[container]` off it says that the sandbox
   needs containers on a Mac, and names Docker Desktop and Podman.
5. Remove the image: `docker rmi sandbox-clis`. Record the engine, its version, the
   macOS version and the result in the table at the top, and take "not tested yet"
   out of `docs/user/concepts/permissions.md`.

### The full turn on a Mac

Runbook for a Mac with Docker Desktop (record each result here):

1. Delta Agent itself must run there first: herdr installed, and the herdr
   socket path working (`delta-agent doctor` without `[container]`). Stop if
   it does not.
2. `docker info --format '{{json .SecurityOptions}} {{.MemTotal}}'`: not
   rootless; note the VM's memory.
3. A scratch config with `[container] enabled = true` and `home` under
   `/Users/<you>` (Docker Desktop shares `/Users`, `/Volumes`, `/private`,
   `/tmp` and `/var/folders` by default), then `delta-agent container build` and
   `delta-agent container login claude` (paste-code flow) and, if Codex is used,
   `delta-agent container login codex` (device code).
4. `delta-agent doctor`: expect the agent-name check as INFO (it needs `/proc`),
   and on `full` no gateway (a gateway is added off Linux). Record the isolation
   and both sandbox probes: whether Docker Desktop's kernel lets bubblewrap
   create its namespaces is unknown.
5. Memory limits: `docker run --rm --memory 6G --memory-reservation 4G
   --memory-swap 7516192768 <image> cat /sys/fs/cgroup/memory.max
   /sys/fs/cgroup/memory.low /sys/fs/cgroup/memory.swap.max`.
6. The full turn: `SMOKE_CONTAINER_HOME=<home> SMOKE_RESUME=1
   scripts/smoke.sh claude` (herdr backend). It also proves herdr detects the
   agent through the engine link on macOS. Then one task by hand on a
   repository under `/Users`.
