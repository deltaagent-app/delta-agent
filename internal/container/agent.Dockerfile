# Delta Agent's built-in agent image. Delta Agent builds it locally, tagged
# delta-agent:<hash of this file>, the first time a task runs in a
# container; `delta-agent container build --pull` rebuilds it with the agents'
# latest releases. The agent runs as the operator's uid, never as root.
#
# The base is named by its full registry path: Podman resolves a short name
# only through an alias file or unqualified-search registries, which a
# distribution need not configure.
FROM docker.io/library/node:24-bookworm-slim

# bubblewrap and socat are Claude Code's sandbox on Linux (Delta Agent's
# Sandboxed mode); Codex uses bubblewrap too, and brings its own when the
# image has none. Containers whose agent sandboxes its commands are started
# so that bubblewrap can create its namespaces (internal/container/sandbox.go).
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      bubblewrap ca-certificates curl git jq less make openssh-client procps python3 ripgrep \
      socat unzip \
 && rm -rf /var/lib/apt/lists/*

# OpenCode 2 is @opencode/cli: opencode-ai stopped at 1.x. The installs
# leave root-owned folders in /tmp (opencode, Node's compile cache) that the
# agent, running as the operator's uid, could not write.
RUN npm install -g @anthropic-ai/claude-code @openai/codex @opencode/cli \
 && npm cache clean --force \
 && rm -rf /tmp/* /root/.npm

# Antigravity CLI is a native binary installed by its own script into
# /usr/local/bin; its staged download under the root home is removed.
RUN curl -fsSL https://antigravity.google/cli/install.sh | bash -s -- --dir /usr/local/bin \
 && rm -rf /root/.cache/antigravity

# The CLIs live in a root-owned folder the agent cannot write: an update
# would fail anyway, so do not try. Rebuild the image to update them.
ENV DISABLE_AUTOUPDATER=1
