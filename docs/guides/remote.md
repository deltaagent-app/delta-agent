# Remote access

Delta Agent is built for one person. Running it on a server (a cloud VM or a
home server) and driving it from a browser or phone is a supported setup:
the agents keep working while your laptop sleeps, on a machine with more
CPU. It is one person, or a small team who trust each other with their own
[accounts](#a-team-on-one-server), not a hosted multi-tenant service.

This guide covers:

1. [What protects a remote Delta Agent](#what-protects-a-remote-delta-agent)
2. [The container on a server](#option-1-the-container-on-a-server) (recommended)
3. [The binary on a server](#option-2-the-binary-on-a-server)
4. [Putting Delta Agent online](#putting-delta-agent-online): Delta Agent's own HTTPS,
   plain reverse proxy, SSH tunnel, Cloudflare Tunnel, Tailscale, or a trusted
   LAN
5. [A team on one server](#a-team-on-one-server): user accounts and roles
6. [Settings](#settings), [browser behaviour](#browser-behaviour),
   [push on a phone](#push-notifications-on-a-phone),
   [triggers from another machine](#triggers-called-from-another-machine),
   [remote herdr](#remote-herdr-experimental) and a
   [checklist](#operational-checklist)

## What protects a remote Delta Agent

The API can start agents, send them any text and answer their permission
prompts, and agents run commands as Delta Agent's user. Anyone who reaches an
unprotected API can do all of that. Transcripts and prompts often contain
source code and secrets. So:

- **Every API call needs a sign-in, by default.** The first start makes an
  operator token, keeps only its SHA-256 and prints a one-time sign-in link.
  With sign-in off (`[server] auth = "off"`, or an older install that never had
  a token) `delta-agent serve` stops at start-up when `[server] addr` (or the HTTPS
  listener) is anything but a loopback address or `[server] public_url` is
  set. `delta-agent token new` turns sign-in on.
- **Guessing is limited.** Ten different wrong tokens from one address in 15
  minutes are answered `429` until the window passes; user account passwords
  have a limit of their own.
- **`[server] public_url` is the remote access switch.** It is the address you
  browse to, such as `https://platform.example.com`. Setting it accepts its
  host (no `allowed_hosts` entry needed) and its origin, points notification
  links at it, marks the sign-in cookie `Secure` for an `https://` address,
  and requires the token.
- **A team signs in with accounts, not the shared token.** With
  [user accounts](#a-team-on-one-server) each person has a password and a
  role, and what they do is recorded under their name; a viewer cannot start
  agents or read stored secrets. An operator's agents still run as
  Delta Agent's user, so operators can reach what that user can.
- **HTTPS keeps the token and your tasks off the wire.** Delta Agent serves it
  itself (`[server] tls = "acme"` for a Let's Encrypt certificate, or
  `"files"` for certificate files), or a TLS-terminating reverse proxy or
  tunnel in front of it does. [Putting Delta Agent online](#putting-delta-agent-online)
  gives several recipes; pick the one that fits your server.
- **The `Host` and `Origin` checks** refuse API requests under an unknown
  name (`403 host_forbidden`, which closes DNS rebinding) and cross-origin
  writes (`403 origin_forbidden`).
- **herdr is never exposed.** It speaks unauthenticated JSON over a Unix
  socket. Never forward it or share its socket directory.

Settings › Health (and `delta-agent doctor`) has a **Remote access** check that
says how other devices reach Delta Agent, whether that is HTTPS, and when the
certificate expires. Beside it, a **Tailscale operator** warning appears when
Tailscale is installed and its operator is Delta Agent's user or the
`[agent_user]` account (see [Tailscale](#tailscale)).

## Option 1: the container on a server

The image holds Delta Agent with its UI, the built-in terminal host (no herdr
needed), git, and four agent CLIs: Claude Code, Codex, OpenCode and
Antigravity CLI. The CLIs are as their makers publish them. Each has its own
terms, which you accept with its maker, and you sign in with your own account
or API key. For an image without them, see
[Building the image yourself](#building-the-image-yourself). Agents run inside
the container as its user (uid 1000), never root. One volume holds
`config.toml`, the database, certificates and the agents' sign-ins, and
another holds your repositories.

The image is `ghcr.io/deltaagent-app/delta-agent`, for linux/amd64 and
linux/arm64. `latest` is the newest release, `1.4.2` one release, and `1.4` the
newest of that line. A pre-release has only its own tag (`1.5.0-rc.1`).
The compose files run
`latest`; `DELTA_AGENT_IMAGE` in `.env` pins another one. The
server needs Docker with the compose plugin (or Podman): no checkout, Go or
Node. The image carries its compose files, so you take them from it. Pulling it
needs no login. To run an image from another registry, set
`DELTA_AGENT_IMAGE` to it, and sign in there first if it is private.

How other devices reach it is a choice from
[Putting Delta Agent online](#putting-delta-agent-online). The image carries a
compose file for the common shapes:

- `compose.yaml` gives Delta Agent its own Let's Encrypt certificate for a public
  host name. That is the shortest setup, so it is shown first below.
- `compose.proxy.yaml` serves plain HTTP on the server's loopback at
  `127.0.0.1:8789`, with no certificate of its own, for a plain reverse proxy,
  SSH tunnel, Cloudflare Tunnel or other tunnel in front.
- `compose.tailscale.yaml` runs a Tailscale sidecar that gives Delta Agent its
  own machine name and certificate on your tailnet, with no public ports.

### With a public host name (Let's Encrypt)

You need a DNS name whose A/AAAA record points at the server, with TCP ports
80 and 443 open to the internet: Let's Encrypt checks the name there before
it issues the certificate. Then, on the server:

```bash
mkdir -p ~/delta-agent && cd ~/delta-agent && \
  image=ghcr.io/deltaagent-app/delta-agent:latest && \
  docker run --rm --entrypoint tar $image \
    -cC /usr/share/delta-agent deploy | tar -x && \
  cd deploy && printf 'DELTA_AGENT_PUBLIC_URL=https://platform.example.com\nDELTA_AGENT_IMAGE=%s\n' $image > .env && \
  docker compose up -d
```

That is the whole setup: the `docker run` pulls the image and writes its
compose files into `~/delta-agent/deploy`, and compose starts the image it
pulled. Compose reads `deploy/.env` for every later command
too (`logs`, `exec`, the update), and the other settings in
[Container settings](#container-settings) go in the same file. On the first
start the container writes its `config.toml`, makes an operator token and
prints a one-time sign-in link:

```bash
docker compose logs platform
#   Delta Agent asks for a sign-in. Open this link to sign your browser in:
#
#     https://platform.example.com/#token=pll_…
```

Open that link on your phone or laptop, within 24 hours. It works once. The
page exchanges its code for an HttpOnly cookie, removes it from the address bar
and shows the operator token, once: keep it in a password manager. The code
travels in the URL's fragment, which the browser never sends to a server or a
proxy log. For another device, paste the token there, or print another link
with `docker compose exec platform delta-agent token url`. The first HTTPS visit
gets the certificate, which takes a few seconds; Delta Agent renews it while it
runs, a third of its lifetime ahead (30 days for Let's Encrypt's usual 90-day
certificates).

Set `DELTA_AGENT_ACME_EMAIL` to hear from Let's Encrypt about a certificate that
failed to renew. To try the setup without using up Let's Encrypt's rate limit,
set `DELTA_AGENT_ACME_CA=https://acme-staging-v02.api.letsencrypt.org/directory`
first (browsers do not trust its certificates), then remove it and delete the
staging certificate with `docker compose exec platform rm -rf
/home/platform/.local/share/delta-agent/acme`.

The token itself is never in the logs, and a used link is worth nothing, so
open it before anyone who reads your container logs does. If somebody was first
(the link says it was used already), see
[A lost or leaked token](#a-lost-or-leaked-token). A link nobody opened is
replaced by the next start.

### Behind a proxy or tunnel

[`deploy/compose.proxy.yaml`](../../deploy/compose.proxy.yaml) serves plain
HTTP on the server's loopback at `127.0.0.1:8789` and publishes no other
port, for a plain reverse proxy, SSH tunnel, Cloudflare Tunnel or another
tunnel described in [Putting Delta Agent online](#putting-delta-agent-online):

```bash
cd ~/delta-agent/deploy        # the compose files, taken from the image as above
printf 'DELTA_AGENT_PUBLIC_URL=https://platform.example.com\nCOMPOSE_FILE=compose.proxy.yaml\n' > .env
echo DELTA_AGENT_IMAGE=ghcr.io/deltaagent-app/delta-agent:latest >> .env
docker compose up -d
docker compose logs platform   # the sign-in link
```

Set `DELTA_AGENT_PUBLIC_URL` to the `https://` address the proxy or tunnel serves
before starting, and put `COMPOSE_FILE=compose.proxy.yaml` in `.env` once so
later `docker compose` commands use the same file. If the tunnel only gives
you its address after it starts, start it first, or set the final address and
restart Delta Agent afterwards. The recipe you choose covers the proxy or tunnel
side.

### Signing the agent CLIs in

The agents sign in inside the container, and their sign-ins stay in the home
volume across restarts and image updates:

- **Claude Code.** With your own subscription, on a server only you use: sign
  in inside with `docker compose exec -it platform claude`, then `/login`; it
  prints a URL to open on any device and asks for the code it shows. On a
  server with several people, store an Anthropic API key under **Settings ›
  Subscriptions › Advanced › Sign-ins** instead
  ([Which Claude sign-in to use](../user/concepts/sign-ins.md#which-claude-sign-in-to-use)).
- **Codex.** `docker compose exec -it platform codex login --device-auth`
  prints a code to enter at the URL it shows. With an API key instead:
  `printenv OPENAI_API_KEY | docker compose exec -T platform codex login --with-api-key`.
- **OpenCode.** `docker compose exec -it platform opencode auth login`.
- **Antigravity CLI.** `docker compose exec -it platform agy login` prints a
  sign-in URL to open on any device and asks for the code it shows;
  `delta-agent container login agy` signs it in for a local `[container]`
  install (with `--no-browser` when the engine runs in a VM).

Then enable the agents in the first-run setup (or Settings ›
Subscriptions). Git needs an identity, and SSH remotes need a key:

```bash
docker compose exec platform git config --global user.name "Your Name"
docker compose exec platform git config --global user.email you@example.com
docker compose exec platform ssh-keygen -t ed25519 -N '' -f /home/platform/.ssh/id_ed25519
docker compose exec platform cat /home/platform/.ssh/id_ed25519.pub   # add it to your forge
```

Clone repositories from the panel: New project › Clone a repository (or the
setup wizard) takes a URL and a branch, shows git's progress, and creates the
project from the clone. A new install puts clones in `/home/platform/projects`
(the projects volume, and the container's working directory) through `[git]
projects_root`; an install from before that key clones into the home volume
until you set it (`docker compose exec platform delta-agent config set
git.projects_root=/home/platform/projects`, then restart). A private
repository over https signs in with a GitHub or GitLab connection's token
(Settings › Connections), so the container needs no credential helper; over
ssh it uses the key above. You can still clone by hand:
`docker compose exec platform git clone git@gitlab.com:you/app.git` into
`/home/platform/projects`, then choose that folder.

### Container settings

Set these in `deploy/.env` (`compose.yaml` passes the public URL, ACME
settings and agents; add others to its `environment`). The entrypoint writes
them into `config.toml` on every start; everything else in that file is yours
to change (`docker compose exec platform delta-agent config
set …`, then restart).

| Variable | Default | Meaning |
| --- | --- | --- |
| `DELTA_AGENT_IMAGE` | `ghcr.io/deltaagent-app/delta-agent:latest` | The image compose runs. Pin a release with its tag (`…/delta-agent:1.4.2`), or name one you built. |
| `DELTA_AGENT_PUBLIC_URL` | (none) | The `https://` address you browse to: `[server] public_url`. |
| `DELTA_AGENT_TLS` | (none) | `acme`, `files`, or empty when a proxy or tunnel serves HTTPS. |
| `DELTA_AGENT_ACME_EMAIL` | (none) | Contact for certificate expiry notices. |
| `DELTA_AGENT_ACME_CA` | Let's Encrypt | Another ACME directory, such as Let's Encrypt's staging. |
| `DELTA_AGENT_TLS_CERT`, `DELTA_AGENT_TLS_KEY` | (none) | PEM files inside the container, for `files`. They are read again when they change. |
| `DELTA_AGENT_ADDR` | `0.0.0.0:8789`, or `127.0.0.1:8789` with `DELTA_AGENT_TLS` | The plain HTTP listener. |
| `DELTA_AGENT_HTTPS_ADDR` | `:8443` | Delta Agent's own HTTPS listener (publish it as 443). |
| `DELTA_AGENT_HTTP_ADDR` | `:8080` | Redirects to HTTPS and answers ACME HTTP-01 challenges (publish it as 80). Empty turns it off. |
| `DELTA_AGENT_AGENTS` | (none) | Agent CLIs to install at start when the image lacks them, such as `claude,codex`. They go to `~/.local` on the home volume. |

Without `DELTA_AGENT_TLS` the container serves plain HTTP on port 8789 for a
proxy or tunnel in front of it. Publish that port on the host's loopback only
(`127.0.0.1:8789:8789`) unless the proxy or tunnel runs on another machine.

### Updating and backing up

In the folder with the compose files and `.env` (if you did not put
`COMPOSE_FILE=…` in `.env`, add `-f compose.proxy.yaml` or
`-f compose.tailscale.yaml` to each command to match the file you use):

```bash
docker compose exec platform delta-agent backup        # into the home volume
docker compose cp platform:/home/platform/.local/share/delta-agent/backups ./backups
docker compose pull && docker compose up -d
```

`pull` fetches the image `DELTA_AGENT_IMAGE` names again: the newest release
for `latest`, nothing new for a pinned version until you change the pin.
Running tasks end when the container stops (their agents run inside it);
tasks resume or retry like after any restart. A release that changes the
database copies it first, and older versions refuse the changed one. To go
back, pin the older image in `.env`, then restore that copy or your backup
with the server stopped ([Restoring a backup](../user/guides/operations.md#restoring-a-backup)):

```bash
docker compose stop platform
docker compose run --rm platform restore                # lists the backups
docker compose run --rm platform restore <file>
docker compose up -d
```

The compose files stay the ones you took. When a release changes them (its
notes say so), take them again with the same `docker run … | tar -x` in
`~/delta-agent`: it rewrites the compose files and keeps `.env`, so put your
own changes in `.env` or in a `compose.override.yaml`, which compose reads
after `compose.yaml`.

The baked-in agent CLIs update with the image; ones `DELTA_AGENT_AGENTS`
installed update with `docker compose exec platform npm install -g <package>`.
OpenCode 2 is the package `@opencode/cli`: an OpenCode 1.x an earlier start
installed from `opencode-ai` is replaced with it on the next start.

### Building the image yourself

From a checkout, `deploy/compose.build.yaml` builds the image instead of
pulling it:

```bash
git clone <repository-url> delta-agent && cd delta-agent/deploy
printf 'DELTA_AGENT_PUBLIC_URL=https://platform.example.com\nCOMPOSE_FILE=compose.yaml:compose.build.yaml\n' > .env
docker compose up -d
```

Every `up` then builds from the checkout (from cache when nothing changed),
and an update is `git pull` and `docker compose up -d`. Use any base compose
file with it (`COMPOSE_FILE=compose.proxy.yaml:compose.build.yaml`, for
example). Building needs BuildKit, which is Docker's buildx plugin
(`docker buildx version`), or Podman; Docker's classic builder stops at
`FROM --platform=$BUILDPLATFORM`.
`docker build --build-arg AGENTS= -t platform:slim .` builds an image without
the agent CLIs, for `DELTA_AGENT_AGENTS` to install the ones you use; run it
with `DELTA_AGENT_IMAGE=platform:slim` in `.env` and without
`compose.build.yaml`.

### Task memory

Give the container a memory limit (`deploy.resources.limits.memory` in
compose, or `docker run --memory`); without one, its tasks share the
server's memory with everything else on it.

Inside the container there is no systemd to give each task a scope of its
own. By default every task shares the container's limit, and Delta Agent
ranks each task's builds, browsers and tests for the kernel's OOM killer
above the agents and the server: when the container runs out of memory, a
task's runaway build is what the kernel kills, not another task's agent or
Delta Agent. Nothing caps a single task, though, so one task can take all of
the container's memory before that happens.

To cap each task at `[task_scope] memory_max` (6G unless you change it), let
the container write its own cgroup. The entrypoint then splits it at start
(everything running in `platform/server`, the tasks in `platform/tasks`),
and Delta Agent starts every task and check in a cgroup of its own with
`memory_high`, `memory_max` and `memory_swap_max`. A task past its limit is
killed inside its own cgroup while the other tasks and the server keep
running. Settings › Health then says "each task runs in its own cgroup".
As under systemd, `memory_high` throttles rather than kills: a task past it
is slowed and reclaimed hard, and with little swap it would stall there long
before it reaches `memory_max`. Delta Agent notices one that is stuck there for
a minute, says so on the task and lifts `memory_high` for the rest of that
run, so it goes on or is killed at `memory_max`. For a kill at the limit
without that minute, set the two equal
(`delta-agent config set task_scope.memory_high=6G`).
Connections to an MCP server that runs as a program need this cgroup too when
projects run in the bubblewrap sandbox: without it nothing can limit such a
program, so it does not start, and the Connections page says so.
The cgroup also lets Delta Agent end what a run leaves behind: a process that
detached from the agent's terminal is ended about a minute after its run.
With the container's shared limit alone Delta Agent cannot tell whose such a
process is, and it runs until the container restarts.

- **Docker.** Only a privileged container may write its cgroup, and the
  entrypoint needs root to split it. Add to the `delta-agent` service:

  ```yaml
      privileged: true
      user: "0"
  ```

  The entrypoint drops to the `delta-agent` user before anything else runs,
  with no capabilities and `no-new-privileges`, so agents still never run as
  root and no setuid binary can raise them. A privileged container still
  sees every device of the server and gets every capability for its root:
  weigh that against the cap. `docker compose exec` now defaults to root,
  so add `-u platform` to the commands on this page, or files in the home
  volume end up owned by root (`docker compose exec -u platform platform
  git config …`).
- **Podman (rootless).** No privileged container, no root: unmask the
  cgroup and map your user to the container's `delta-agent` user, which then
  owns the cgroup:

  ```yaml
      security_opt:
        - unmask=/sys/fs/cgroup
      userns_mode: keep-id:uid=1000,gid=1000
  ```

The entrypoint logs `each task gets a cgroup of its own` at start when the
split worked (`docker compose logs platform`); without the opt-in it leaves
the cgroup alone.

### The project sandbox in the container

A project with [the sandbox](../user/concepts/permissions.md#the-sandbox-of-a-project)
on starts its tasks with bubblewrap in this container. Docker and Podman forbid
that by default, so the start is refused until you loosen the container with
`compose.sandbox.yaml`. Copy it and `sandbox-seccomp.json` from
[`deploy/`](../../deploy) next to your compose file, and name both in `.env`:

```
COMPOSE_FILE=compose.yaml:compose.sandbox.yaml
```

Then run `docker compose up -d`. `docker compose exec platform delta-agent doctor`
says whether it works.

Each setting counts for every process in the container, also for tasks of
projects without the sandbox:

| Setting | What it opens |
| --- | --- |
| `seccomp=./sandbox-seccomp.json` | A process can make a user namespace and mount inside it, without any right on the host. That reaches more of the kernel's code, where a kernel bug could be used to get out. The profile still refuses the calls for kernel keys, BPF, io_uring and loading modules |
| `systempaths=unconfined` | All of `/proc` and `/sys` is visible. Delta Agent's user cannot write the kernel's settings there or read its memory. A process that is root in the container could change some of them |
| `apparmor=unconfined` | Docker's AppArmor profile no longer applies. It has no effect on a host without AppArmor |

Agents in the sandbox do not get these: they cannot make a namespace again, and
a stricter filter holds them. So the sandbox keeps a task from Delta Agent's data
and from other tasks, and the container stays the boundary with the host.

- **Ubuntu 23.10 and newer with Docker.** The host allows user namespaces only to
  programs with an AppArmor profile. Load the one for bubblewrap once, on the host:

  ```bash
  sudo apt-get install apparmor-profiles
  sudo install -m 644 /usr/share/apparmor/extra-profiles/bwrap-userns-restrict /etc/apparmor.d/
  sudo apparmor_parser -r /etc/apparmor.d/bwrap-userns-restrict
  ```

  Rootless Podman on Ubuntu does not need it.
- **Podman** takes the same three settings, as `--security-opt`.
- **Limits.** A task's memory and processor limits are held only as far as
  [Task memory](#task-memory) is set up; the task page shows which ones are.
- **SELinux hosts** (Fedora, RHEL) are not tested.

Do not use `--privileged` or mount the engine's socket for this. `--privileged`
gives root in the container every right on the host's devices and kernel. Who
reaches the socket can start a container with the host's whole disk in it, so
every agent outside the sandbox would own the host.

### What the container does not do

- Agents run as the container's user, and the container is their boundary,
  unless you let it start
  [the sandbox of a project](#the-project-sandbox-in-the-container).
- It has no Docker socket for
  [container isolation](../user/guides/container-isolation.md#container-isolation), no separate
  [agent user](../user/guides/agent-user.md#agent-user), and no systemd for task memory
  limits (see [Task memory](#task-memory)).
- It runs the built-in terminal host, not herdr. `docker compose exec -it
  platform delta-agent attach` shows a task's terminal.

## Option 2: the binary on a server

Build Delta Agent (`make build`) or copy the binary and run it under your user.
`delta-agent service install --boot` makes it a systemd user service that starts
at boot, before anyone logs in (linger), and again after a crash; stopping or
restarting it never ends an agent
([Start at login](../user/getting-started/install.md#start-at-login)). Then choose one recipe in
[Putting Delta Agent online](#putting-delta-agent-online). Each recipe sets
`[server] public_url`; `delta-agent service restart` after changing `[server]`
settings. The first start prints the sign-in link; after that, `delta-agent
token url` does, with `public_url` in it.

### A lost or leaked token

Two commands, run as the user that owns the data directory (in the container:
`docker compose exec platform delta-agent token url`), get you back in:

1. **`delta-agent token url`** prints a one-time link for the running server, good
   for 15 minutes. It needs neither the token nor a restart.
2. Signed in, **Settings › Access › New operator token** replaces the token at
   once, shows it once, signs every other browser and script out, and moves the
   secrets key to it.

Do this before you restart the server: while it runs it holds the secrets key
open, and that is what moves the key without the old token. After a restart
the key is locked until somebody signs in with the token (or an admin's
password), and a new token is refused, because the sealed secrets could not be
opened again.

From a shell, `delta-agent token rotate` (the same as `token new`) replaces the
token and prints a new sign-in link; restart the server to use it. It needs the
current token to lock the secrets key under the new one:

```bash
printf '%s\n' "$CURRENT_TOKEN" | delta-agent token rotate --current-token-stdin
```

See [Secrets key](../user/guides/secrets-key.md#secrets-key) for what is left when the token
is lost and the key is locked.

## Putting Delta Agent online

The recipes below are alternatives. Every one sets `[server] public_url` in
`config.toml` to the `https://` address people browse to (or
`DELTA_AGENT_PUBLIC_URL` in the container's `.env`) and restarts the server,
which asks for a sign-in as always. On a server that has run before, `delta-agent
token url` then prints a sign-in link with the new address; a first start
prints its own. Agents and local scripts keep using the loopback
listener (`[server] addr`, default `127.0.0.1:8789`) either way.

For the container, use `compose.proxy.yaml` with every recipe except
Delta Agent's own HTTPS (the default `compose.yaml`) and the Tailscale sidecar
(`compose.tailscale.yaml`). The recipes only change how the outside reaches
that loopback port.

### Delta Agent serves HTTPS itself

Needs a DNS name for the server and ports 80 and 443 open, or certificate
files from any certificate authority or ACME client.

**With Let's Encrypt.** Run as Delta Agent's user:

```bash
delta-agent config set server.public_url=https://platform.example.com \
  server.tls=acme server.acme_email=you@example.com server.http_addr=:80
# restart the server, then:
delta-agent token url
```

HTTPS listens on `:443` (`server.https_addr`) and plain HTTP on port 80
redirects to it. A user who is not root may not bind ports below 1024: grant
the binary that one capability with
`sudo setcap cap_net_bind_service=+ep "$(command -v platform)"` (again after
each update), or listen on `:8443` and `:8080` and forward 443 and 80 to
them in the firewall. `[server] addr` stays `127.0.0.1:8789`: agents and
local scripts keep using plain HTTP on loopback. `server.acme_ca` selects
another ACME directory, such as Let's Encrypt's staging one for a first try.
The container's `compose.yaml` does this with `DELTA_AGENT_PUBLIC_URL` and the
`DELTA_AGENT_ACME_*` variables in `.env`.

**With certificate files.** Point `tls_cert` and `tls_key` at a PEM
certificate and key from any source:

```bash
delta-agent config set server.public_url=https://platform.example.com \
  server.tls=files server.https_addr=:443 \
  server.tls_cert=~/.config/delta-agent/tls.crt server.tls_key=~/.config/delta-agent/tls.key
# restart the server, then:
delta-agent token url
```

Delta Agent reads the files again when they change, so a renewal script needs
no restart. In the container, set `DELTA_AGENT_TLS=files` and point
`DELTA_AGENT_TLS_CERT` and `DELTA_AGENT_TLS_KEY` at the files inside it. The
[Tailscale](#tailscale) recipe shows `tailscale cert` as one way to produce
these files.

### Plain reverse proxy

A reverse proxy on the same server, or one that can reach its loopback port,
terminates TLS and forwards to `127.0.0.1:8789`. Any proxy works; nginx and
Caddy are shown as examples. On Delta Agent, set the public address; leave
`server.tls` empty so the proxy serves HTTPS:

```bash
delta-agent config set server.public_url=https://platform.example.com
# restart the server, then:
delta-agent token url
```

With Caddy:

```caddyfile
https://platform.example.com {
    reverse_proxy 127.0.0.1:8789
}
```

With nginx (with certificates from your ACME client or certificate
authority):

```nginx
server {
    listen 443 ssl http2;
    server_name platform.example.com;

    ssl_certificate     /etc/letsencrypt/live/platform.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/platform.example.com/privkey.pem;

    location / {
        proxy_pass http://127.0.0.1:8789;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_buffering off;
        proxy_read_timeout 1h;
    }
}
```

A proxy that keeps the `Host` header needs nothing else; one that rewrites
`Host` to `127.0.0.1:8789` still works, since loopback is always accepted and
`public_url`'s origin passes the origin check. Send `X-Forwarded-Proto: https`
(or `$scheme` as nginx does) so the sign-in cookie is marked `Secure` and
origin checks treat the request as HTTPS. Disable response buffering and
allow long-lived responses: the event stream (SSE) stays open. The container's
`compose.proxy.yaml` publishes `127.0.0.1:8789:8789` for this.

### SSH tunnel

Without any public listener, forward the loopback port over SSH:

```bash
ssh -N -L 8789:127.0.0.1:8789 user@host
```

Then browse `http://127.0.0.1:8789` locally. The tunnel ends on the server's
loopback, so no firewall change is needed and the server may run without a
token; set one anyway if other users share the host. To keep the tunnel
stable, put it in `~/.ssh/config` (`LocalForward 8789 127.0.0.1:8789`) or use
`ServerAliveInterval`/`autossh`. Binding the local end to another interface
(`-L 0.0.0.0:8789:127.0.0.1:8789`) exposes plain HTTP to that interface, so
only do that on a network you trust. Web Push needs an HTTPS origin, so use
another recipe when you want push notifications on a phone. With the
container, use `compose.proxy.yaml` (it publishes the loopback port) and
tunnel to it.

### Cloudflare Tunnel

`cloudflared` makes an outbound connection to Cloudflare, so the server needs
no inbound ports and no public IP; Cloudflare terminates HTTPS at its edge for
the host name you connect. Install `cloudflared` on the server (see
Cloudflare's downloads page for the package for your system) and set Delta Agent
to listen on loopback as the binary default does, or run the container with
`compose.proxy.yaml`. Set `[server] public_url` to the `https://` address you
will use, restart the server and run `delta-agent token url` for a sign-in link.

For a quick test without an account, run:

```bash
cloudflared tunnel --url http://127.0.0.1:8789
```

It prints a temporary `https://<random>.trycloudflare.com` address. Set that
address as `server.public_url` (or `DELTA_AGENT_PUBLIC_URL`) and restart Delta Agent;
the address changes each time the quick tunnel runs, so it is not for daily
use.

For a stable host name:

```bash
cloudflared tunnel login
cloudflared tunnel create platform
cloudflared tunnel route dns platform platform.example.com
```

Write `~/.cloudflared/config.yml`, naming the credentials file the create
command wrote (the tunnel id is printed by `cloudflared tunnel list`):

```yaml
tunnel: platform
credentials-file: /home/you/.cloudflared/<tunnel-id>.json
ingress:
  - hostname: platform.example.com
    service: http://127.0.0.1:8789
  - service: http_status:404
```

Run `cloudflared tunnel run platform` under your service manager, or install
it as a service with `sudo cloudflared service install` using the same config
in `/etc/cloudflared/config.yml`. Cloudflare sends the public `Host` and
`X-Forwarded-Proto: https`; `public_url` matches them. Delta Agent's token is
still required. Cloudflare Access can add another sign-in layer in front, but
it does not replace the token or accounts.

### Tailscale

Tailscale puts the server and your devices on a private tailnet, so no port
is open to the internet; MagicDNS and HTTPS certificates give the machine a
`https://<machine>.<tailnet>.ts.net` name. Turn on MagicDNS and HTTPS
certificates in the tailnet's DNS page first.

**`tailscale serve` in front.** No public ports. The tailnet name gets a
certificate from Tailscale, which also renews it:

```bash
sudo tailscale serve --bg 8789
delta-agent config set server.public_url=https://box.tail1234.ts.net
# restart the server, then:
delta-agent token url
```

`tailscale serve status` shows the URL, and the setting survives a reboot.
Use `sudo`. Without it, `tailscale serve` suggests making your user
Tailscale's operator (`tailscale set --operator=$USER`). By default agents
run as Delta Agent's user, so do not make that user the operator: an operator
can change any Tailscale setting, `tailscale funnel` included, which puts a
port on the public internet. Settings › Health and `delta-agent doctor` read
`tailscale debug prefs` and warn when the operator is Delta Agent's user or the
`[agent_user]` account; `sudo tailscale set --operator=` clears it.

**`tailscale cert` with Delta Agent's own HTTPS.** Delta Agent serves the
certificate itself, with no proxy. First, once, let Delta Agent's user fetch
Tailscale certificates and change nothing else (`TS_PERMIT_CERT_UID`; on a
systemd host):

```bash
sudo mkdir -p /etc/systemd/system/tailscaled.service.d
printf '[Service]\nEnvironment=TS_PERMIT_CERT_UID=%s\n' "$USER" |
  sudo tee /etc/systemd/system/tailscaled.service.d/platform-cert.conf
sudo systemctl daemon-reload && sudo systemctl restart tailscaled
```

Then, as Delta Agent's user and without `sudo`, fetch the certificate into
files. Listen for HTTPS on the machine's tailnet address only
(`tailscale ip -4`), not on every interface as the default `:443` would:

```bash
tailscale cert --cert-file ~/.config/delta-agent/tls.crt \
  --key-file ~/.config/delta-agent/tls.key box.tail1234.ts.net
delta-agent config set server.public_url=https://box.tail1234.ts.net \
  server.tls=files server.https_addr=100.101.102.103:443 \
  server.tls_cert=~/.config/delta-agent/tls.crt server.tls_key=~/.config/delta-agent/tls.key
# restart the server, then:
delta-agent token url
```

The certificate lasts 90 days at most, and `tailscale cert` does not renew
it by itself. A daily user timer does. `tailscale cert` rewrites the files
only when Tailscale has a newer certificate, and Delta Agent reads them again
when they change:

```bash
mkdir -p ~/.config/systemd/user
cat > ~/.config/systemd/user/platform-cert.service <<'EOF'
[Unit]
Description=Renew Delta Agent's Tailscale certificate

[Service]
Type=oneshot
ExecStart=tailscale cert --cert-file %h/.config/delta-agent/tls.crt --key-file %h/.config/delta-agent/tls.key box.tail1234.ts.net
EOF
cat > ~/.config/systemd/user/platform-cert.timer <<'EOF'
[Unit]
Description=Renew Delta Agent's Tailscale certificate daily

[Timer]
OnCalendar=daily
RandomizedDelaySec=1h
Persistent=true

[Install]
WantedBy=timers.target
EOF
systemctl --user daemon-reload && systemctl --user enable --now platform-cert.timer
sudo loginctl enable-linger "$USER"   # user timers run while nobody is signed in
```

Keep the renewal away from root, in a crontab or a timer. By default
agents run as Delta Agent's user and can change anything in
`~/.config/delta-agent`, so they could put a symlink there and lead a root job
that writes or `chown`s those files to a file anywhere on the machine.

**In the container.** [`deploy/compose.tailscale.yaml`](../../deploy/compose.tailscale.yaml)
adds a Tailscale container that gives Delta Agent its own machine name on your
tailnet and an HTTPS certificate for it; Delta Agent shares its network and
listens on loopback only. Create an auth key in Tailscale's admin console
(Settings › Keys), then:

```bash
cd ~/delta-agent/deploy        # the compose files, taken from the image as above
printf 'TS_AUTHKEY=tskey-auth-…\nTS_TAILNET=tail1234.ts.net\n' > .env && chmod 600 .env
printf 'COMPOSE_FILE=compose.tailscale.yaml\n' >> .env
echo DELTA_AGENT_IMAGE=ghcr.io/deltaagent-app/delta-agent:latest >> .env
docker compose up -d
docker compose logs platform   # the sign-in link
```

`TS_TAILNET` is your tailnet's DNS name, shown on the admin console's DNS
page; the machine is called `delta-agent` unless you set `TS_HOSTNAME`. The
sign-in link is `https://platform.tail1234.ts.net/#token=pll_…`, reachable from
every device signed in to the tailnet. Keep `COMPOSE_FILE=compose.tailscale.yaml`
in `.env` so later `docker compose` commands use this file.

Delta Agent does not join the tailnet by itself (Tailscale's `tsnet`): it would
make the binary at least a third larger, and agents could read the node key
it keeps.

### Trusted LAN over plain HTTP

Use this only on a network you trust. Every request carries the token over
plain HTTP, so a device that can watch LAN traffic can read it. Prefer an
encrypted recipe above (a plain reverse proxy, SSH tunnel, Cloudflare Tunnel
or Tailscale) unless the network itself is trusted.

```bash
delta-agent config set server.addr=0.0.0.0:8789 \
  server.allowed_hosts=192.168.1.20,hostname.local,hostname
# restart the server, then:
delta-agent token url
```

- `allowed_hosts` must contain the LAN IP and every host name you browse to.
  Loopback is always allowed; a bare host matches any port. (Or set
  `server.public_url=http://hostname.local:8789` for the one name you use.)
- Allow TCP 8789 through the host firewall for the LAN subnet. Do not
  port-forward it on the router.
- Check from another device with `curl http://HOST:8789/api/health` (public
  but host-checked) and
  `curl -H "X-Platform-Token: …" http://HOST:8789/api/dashboard`.
- If the LAN IP is DHCP-assigned, use the mDNS `.local` name where possible.

## A team on one server

When more than one person uses the server, give each their own account
instead of sharing the token ([User accounts and roles](../user/concepts/accounts.md#user-accounts-and-roles)):

```bash
delta-agent user add ada --role admin       # on the server; asks for a password
delta-agent user add bob --role operator
delta-agent user add cy --role viewer
```

or create the first admin under Settings → Users and add the rest there.
Add `--projects Atlas:operator,Pulse:viewer` to limit an operator or viewer
to some projects ([Project membership](../user/concepts/accounts.md#user-accounts-and-roles)).
From then on every browser signs in with a username and password, and
scripts use a personal API token (Settings → Your account) instead of the
operator token. Keep the operator token set as well: it remains the way in if
every admin password is lost (or use `delta-agent user passwd` on the server),
and it is what unlocks the secrets key. Sign-in attempts
are limited per username (five failures in 15 minutes), but a password is
only as strong as its owner made it, so keep HTTPS on and prefer a private
network or tunnel to a public address.

The server still refuses a non-loopback listener or a `public_url` without
the operator token: accounts sit beside the token, they do not replace it.

## Settings

All in `[server]` of `config.toml`, read at start-up:

| Key | Default | Meaning |
| --- | --- | --- |
| `addr` | `127.0.0.1:8789` | Plain HTTP listener. Agents' `DELTA_AGENT_URL` and local scripts use it. |
| `auth` | `on` | Every API call needs a sign-in. `off` lets any program on the machine act as you, on loopback without a `public_url` only. A file without the key is an older one: on when a token is set, and for an install that has not run yet. |
| `token_sha256` | (none) | Hex SHA-256 of the operator token. The first start, `delta-agent token new` and Settings › Access write it. (`token` holds the token in plain text instead, where agents can read it.) |
| `public_url` | (none) | The address other devices use. Its host and origin are allowed; notification links use it; the token is required. |
| `tls` | (none) | `acme` or `files`: Delta Agent serves HTTPS on `https_addr`. Needs an `https://` `public_url`. |
| `https_addr` | `:443` | Delta Agent's HTTPS listener. Must differ from `addr`. |
| `http_addr` | (none) | With `tls`: redirects plain HTTP to `public_url` and answers ACME HTTP-01 challenges. |
| `acme_email` | (none) | Contact the certificate authority may write to. |
| `acme_ca` | Let's Encrypt | The ACME directory URL. |
| `acme_dir` | `<data dir>/acme` | The ACME account key and certificates. |
| `tls_cert`, `tls_key` | (none) | PEM files for `tls = "files"`, read again when they change. |
| `allowed_hosts` | `[]` | More host names the API accepts (beyond loopback, `addr`'s host and `public_url`'s). |
| `allowed_origins` | `[]` | More origins accepted on writes, for a UI served from another origin. |

`acme` gets the certificate with the TLS-ALPN-01 challenge on the HTTPS
listener, which must be reachable as port 443 under `public_url`'s name, or
with HTTP-01 on `http_addr` when that is reachable as port 80. Delta Agent
sends `Strict-Transport-Security` on its own HTTPS.

`delta-agent config set server.KEY=VALUE …` changes these from a shell and keeps
the file's comments; `delta-agent config unset server.KEY` removes one.

## Browser behaviour

The page itself loads without a token. `GET /api/auth/status` returns
`{required: true, authenticated: false}` and the UI shows the sign-in screen,
or, opened from a sign-in link, signs in with the link's code or token.
`POST /api/auth/session` sets an HttpOnly `SameSite=Strict` cookie for 30
days; the event stream authenticates with it too. The cookie holds a session,
not the token: Sign out (Settings › Access) ends it on the server, and a new
operator token ends every one. Scripts send
`Authorization: Bearer <token>` or `X-Platform-Token` instead.

Writes (`POST`/`PATCH`/`DELETE`) with an `Origin` that is neither the request
host, `public_url` nor in `allowed_origins` get `403 origin_forbidden`;
requests without `Origin` (curl, most same-origin fetches) pass. The check
honours `X-Forwarded-Proto`, so an `https` origin compares against port 443
behind a proxy. The cookie is marked `Secure` when Delta Agent serves HTTPS, when
a proxy sends `X-Forwarded-Proto: https`, or when the request came in under an
`https://` `public_url`'s host; on a direct `http://127.0.0.1` session it is
not.

## Push notifications on a phone

Web Push needs a secure origin, so a phone gets push only through an HTTPS
address, never over plain-HTTP LAN access or an SSH tunnel. Once the phone
reaches Delta Agent over HTTPS (from any recipe in
[Putting Delta Agent online](#putting-delta-agent-online)):

1. Notification links use `[server] public_url`. To point them elsewhere, set
   `[notifications] public_url` (or Settings → Notifications → Links).
2. On iOS (16.4 or later), open the URL in Safari, Share → **Add to Home
   Screen**, and open Delta Agent from the icon: iOS gives push only to a home
   screen app. On Android, Chrome's **Install app** is optional.
3. Settings → Notifications → **This device** → turn push on, allow
   notifications, then **Test**.

What crosses the network: Delta Agent posts each notification to the phone's push
service (Apple, Google or Mozilla, chosen by the browser), encrypted to the
device (RFC 8291) and signed with Delta Agent's own VAPID key, so the service
cannot read it. The server therefore needs outbound HTTPS to that service, as
it does for a Slack webhook. A notification shows the task title and the
agent's question or error on the lock screen; turn push off for a device, or
narrow its events and projects, if that is more than a lock screen should
show. Opening it still needs the token: the phone keeps the login cookie like
any browser session.

## Triggers called from another machine

`POST /api/triggers/{id}/fire` is the one API route that does not need the
Delta Agent token; the caller authenticates with the trigger's own secret instead
(see the [API contract](../contracts/api.md#triggers)). Every other guard still
applies, so a CI runner or script on another host must:

- reach Delta Agent under `public_url`'s host, a name in `allowed_hosts` or the
  concrete listen address, or the call fails with `403 host_forbidden` before
  the secret is checked;
- send no `Origin` header, or one that passes the origin check (curl sends
  none);
- use HTTPS when it leaves the trusted network, because the secret travels in
  a header exactly like the token does.

Treat a trigger secret like the token for that one action: it can create tasks
in its project, nothing else. Rotate it from the Automations page if it leaks.

## Remote herdr (experimental)

This is not how to run Delta Agent on a server: for that, run all of Delta Agent
there (above). `[herdr] remote` is for the opposite split, where Delta Agent runs
here and herdr's terminals on another machine through herdr's own SSH remote
mode:

```toml
[herdr]
session = "delta-agent"
remote = "devbox.tailnet"     # an SSH target; empty = local (default)
```

With this set, a missing local session is started as
`herdr --remote devbox.tailnet --session delta-agent server`. Delta Agent still
connects to the local session socket
(`~/.config/herdr/sessions/<name>/herdr.sock`), so `herdr --remote` must
provide that socket; if it does not, startup fails with herdr's error.

Caveats:

- It is never enabled by default and has not been tested across herdr
  versions.
- Transcripts (`~/.claude`, `~/.codex`, `~/.local/share/opencode`,
  `~/.gemini/antigravity-cli`) are read on the machine where **Delta Agent**
  runs, not where the agent runs, so a remote agent's conversation stays empty
  unless those files are shared. The terminal drawer or herdr can still be
  watched.
- Agent binaries are looked up on Delta Agent's machine while herdr starts them
  on the other, so the installed check can disagree with reality.
- Approvals, stop and merge all act through the socket, with no separate
  authentication.

`delta-agent doctor` prints the configured remote target and marks it
experimental.

## Operational checklist

- [ ] Sign-in is on (`[server] auth`), `config.toml` holds only the operator
      token's SHA-256, and you saved the token.
- [ ] With more than one person: each has their own account with the least
      role they need (viewer for read-only), and scripts use personal API
      tokens rather than the shared one.
- [ ] `public_url` is the `https://` address you browse to.
- [ ] HTTPS is served by Delta Agent (`tls`) or a proxy or tunnel in front;
      Settings › Health's Remote access check is green.
- [ ] Only the intended listeners are reachable: `ss -ltnp` on the server, and
      in the container the published ports. herdr never listens on a network
      socket.
- [ ] If Tailscale is installed on the host: Delta Agent's user is not Tailscale's
      operator (the `OperatorUser` that `tailscale debug prefs` prints, if
      any, is another account; Settings › Health warns otherwise), and no
      root job writes or `chown`s files in Delta Agent's folders.
- [ ] A remote trigger caller reaches Delta Agent under `public_url`'s host,
      over HTTPS.
- [ ] The server comes back after a reboot: the container's restart policy,
      or `delta-agent service install --boot` for the binary
      (`delta-agent service status` says "at boot").
- [ ] Backups are configured (`[storage] backup_dir`, `backup_time`,
      `daily_backups`, `weekly_backups`) and copied off the machine before
      exposing the UI.
- [ ] Retention (`[storage] retention_days`) is chosen deliberately; it deletes
      terminal task history, not just UI rows.
