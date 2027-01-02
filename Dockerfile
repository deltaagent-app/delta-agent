# Delta Agent as a container: the server with its embedded UI, the built-in
# terminal host ([runtime] backend = "direct", no herdr needed), git and the
# agent CLIs. docs/guides/remote.md runs it on a server; deploy/ holds the
# compose files, which the image carries too (/usr/share/delta-agent/deploy).
#
# The release workflow (.github/workflows/release.yml, scripts/publish-image.sh)
# publishes it for linux/amd64 and linux/arm64 as
# ghcr.io/deltaagent-app/delta-agent.
# To build it yourself (BuildKit, i.e. Docker's buildx plugin, or Podman):
#
#   docker build -t delta-agent .                        claude, codex, opencode and agy
#   docker build -t delta-agent:slim --build-arg AGENTS= .
#                                                     no agent CLI; DELTA_AGENT_AGENTS
#                                                     installs them at start
#
# The UI and the binary build on the builder's own platform, the binary
# cross-compiled for the target, so only the last stage runs emulated in a
# build for another architecture.
#
# The agents run inside this container as its user, uid 1000, never root.
# Started as root (user: "0", only to give each task a cgroup of its own:
# docs/guides/remote.md, Task memory), the entrypoint drops to that user
# before anything else runs.

ARG NODE_IMAGE=docker.io/library/node:24-bookworm-slim
ARG GO_IMAGE=docker.io/library/golang:1.27-bookworm

# --- the UI ---------------------------------------------------------------
FROM --platform=$BUILDPLATFORM ${NODE_IMAGE} AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
# Help reads the glossary at build time.
COPY docs/glossary.md /src/docs/glossary.md
RUN npm run build

# --- the server -----------------------------------------------------------
FROM --platform=$BUILDPLATFORM ${GO_IMAGE} AS server
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
# The module root embeds the changelog, which What's new shows, and the
# script behind `delta-agent agent-user`.
COPY changelog.go agentuser.go CHANGELOG.md ./
COPY scripts/agent-user-setup.sh scripts/
COPY cmd/ cmd/
COPY internal/ internal/
COPY --from=web /src/web/dist/ internal/api/dist/
COPY scripts/notices.sh scripts/
# The semver delta-agent version prints (scripts/publish-image.sh passes the
# release's, or scripts/version.sh's); empty reports 0.0.0-dev.
ARG VERSION=
# The tracker Report a problem opens when config.toml names none; only
# scripts/publish-image.sh sets it, for an official release.
ARG ISSUE_URL=
ARG TARGETOS TARGETARCH
RUN GOOS=$TARGETOS GOARCH=$TARGETARCH scripts/notices.sh internal/api/dist
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=${VERSION} -X deltaagent.app/delta-agent/internal/config.defaultIssueURL=${ISSUE_URL}" -o /out/delta-agent ./cmd/delta-agent

# --- the image ------------------------------------------------------------
FROM ${NODE_IMAGE}

# git for worktrees and the agents; bubblewrap and socat are Claude Code's
# sandbox on Linux; tini reaps the terminal host and the agents' processes;
# the rest is what agents commonly reach for. Delta Agent's OOM rank keeper
# reads /proc with awk (mawk, in the base image) and the entrypoint drops
# from root with setpriv (util-linux, likewise).
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      bubblewrap ca-certificates curl git jq less make openssh-client procps python3 ripgrep \
      socat tini unzip \
 && rm -rf /var/lib/apt/lists/*

# The agent CLIs baked in. npm names map to their npm packages and agy is a
# native binary installed by its own script; an empty AGENTS builds the slim
# variant. OpenCode 2 is @opencode/cli (opencode-ai stopped at 1.x); its
# postinstall picks the binary for the architecture. Each step is a command of
# its own, since set -e ignores a failure inside "a && b" and "a | b", and an
# image without its agents must not build. Install them as their makers publish
# them: no patches, no credentials, no setting that removes a sign-in method
# (docs/notes/claude-sign-in-policy.md, The container images).
ARG AGENTS="claude codex opencode agy"
RUN set -e; pkgs=""; install_agy=; \
    for agent in $AGENTS; do \
      case "$agent" in \
        claude) pkgs="$pkgs @anthropic-ai/claude-code" ;; \
        codex) pkgs="$pkgs @openai/codex" ;; \
        opencode) pkgs="$pkgs @opencode/cli" ;; \
        agy) install_agy=1 ;; \
        *) echo "unknown agent $agent (claude, codex, opencode, agy)" >&2; exit 1 ;; \
      esac; \
    done; \
    if [ -n "$pkgs" ]; then npm install -g --no-audit --no-fund $pkgs; npm cache clean --force; fi; \
    if [ -n "$install_agy" ]; then \
      curl -fsSL https://antigravity.google/cli/install.sh -o /tmp/agy-install.sh; \
      bash /tmp/agy-install.sh --dir /usr/local/bin; \
    fi; \
    for agent in $AGENTS; do command -v "$agent"; done; \
    rm -rf /tmp/* /root/.npm /root/.cache/antigravity

# The node image's uid 1000 becomes Delta Agent's user. Its home is the data
# volume: config.toml, the database, the agents' sign-ins and the projects.
RUN usermod --login platform --home /home/platform --move-home node \
 && groupmod --new-name platform node \
 && mkdir -p /home/platform/projects /home/platform/.config /home/platform/.local/share \
 && chown -R platform:platform /home/platform

COPY --from=server /out/delta-agent /usr/local/bin/delta-agent
COPY deploy/entrypoint.sh /usr/local/bin/delta-agent-entrypoint
# The compose files, so a server needs no checkout to get them:
#   docker run --rm --entrypoint tar <image> -cC /usr/share/delta-agent deploy | tar -x
COPY deploy/compose.yaml deploy/compose.proxy.yaml deploy/compose.tailscale.yaml deploy/tailscale-serve.json \
     deploy/compose.sandbox.yaml deploy/sandbox-seccomp.json \
     /usr/share/delta-agent/deploy/
# Delta Agent's own license. The agent CLIs and Debian packages keep theirs.
COPY LICENSE /usr/share/delta-agent/LICENSE
LABEL org.opencontainers.image.licenses="EUPL-1.2"

# Agent CLIs DELTA_AGENT_AGENTS installs at start go to ~/.local, on the volume,
# and come first on PATH so they can be updated in place. The baked-in ones
# live in a folder the user cannot write: an image rebuild updates them.
ENV HOME=/home/platform \
    NPM_CONFIG_PREFIX=/home/platform/.local \
    PATH=/home/platform/.local/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
    DISABLE_AUTOUPDATER=1 \
    DELTA_AGENT_IN_CONTAINER=1

USER platform
WORKDIR /home/platform/projects

# 8789: plain HTTP (behind a proxy, or for agents and scripts inside);
# 8443 and 8080: Delta Agent's own HTTPS and its redirect, with DELTA_AGENT_TLS.
EXPOSE 8789 8443 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s \
  CMD curl -fsS http://127.0.0.1:8789/api/health >/dev/null || exit 1

ENTRYPOINT ["/usr/bin/tini", "--", "delta-agent-entrypoint"]
CMD ["serve"]
