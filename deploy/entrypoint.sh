#!/bin/sh
# Delta Agent's container entrypoint. For `serve` (the default) it installs the
# agent CLIs DELTA_AGENT_AGENTS asks for, writes the listener settings from the
# environment into config.toml, then runs the server with any flags after
# `serve`; the server's first start makes the operator token and prints a
# one-time sign-in link. Any other command runs as `delta-agent <command>`, so
# `docker compose run --rm platform doctor` works.
#
# Environment (docs/guides/remote.md):
#   DELTA_AGENT_PUBLIC_URL   the https:// address people browse to; empty: none
#   DELTA_AGENT_TLS          "" (a proxy serves HTTPS, or none), "acme" or "files"
#   DELTA_AGENT_ACME_EMAIL   contact for certificate expiry notices (acme)
#   DELTA_AGENT_ACME_CA      ACME directory; default Let's Encrypt production
#   DELTA_AGENT_TLS_CERT, DELTA_AGENT_TLS_KEY
#                         certificate files inside the container (files)
#   DELTA_AGENT_ADDR         plain HTTP listener; default 0.0.0.0:8789, or
#                         127.0.0.1:8789 when Delta Agent serves HTTPS itself
#   DELTA_AGENT_HTTPS_ADDR   default :8443     DELTA_AGENT_HTTP_ADDR  default :8080
#   DELTA_AGENT_AGENTS       agent CLIs to install when missing, e.g. "claude,codex"
#
# Each task's memory limit (docs/guides/remote.md, Task memory): the image
# has no systemd to give a task a scope, so when the container may write its
# own cgroup this splits it once at start. Everything already running moves
# to platform/server, the memory controller is handed to platform/tasks, and
# platform/ is given to the platform user; Delta Agent then makes a cgroup with
# [task_scope]'s limits there for every task and check. Docker needs
# --privileged for that, Podman --security-opt unmask=/sys/fs/cgroup; both
# also start the container as root (user: "0"), and this drops to the
# delta-agent user before anything else runs. Podman with --userns=keep-id
# needs no root: the delta-agent user owns the cgroup already. A read-only
# cgroup leaves the container as it was: its own memory limit bounds every
# task together, and Delta Agent ranks each task's builds and browsers for the
# kernel's OOM killer above the agents and the server.
set -eu

setup_task_cgroups() {
	cg=/sys/fs/cgroup
	# Only the container's own cgroup namespace, whose root this shell is
	# in: with --cgroupns=host the mount is the server's whole hierarchy.
	self=
	while read -r line; do
		case "$line" in 0::*) self=${line#0::} ;; esac
	done </proc/self/cgroup
	[ "$self" = / ] || return 0
	[ -w "$cg/cgroup.subtree_control" ] || return 0
	read -r controllers <"$cg/cgroup.controllers" || return 0
	case " $controllers " in *" memory "*) ;; *) return 0 ;; esac
	mkdir -p "$cg/delta-agent/server" "$cg/delta-agent/tasks" || return 0
	# A cgroup that holds processes cannot hand a controller to its
	# children, so everything moves out of the container's own; this shell
	# goes first in the list it reads, so nothing it starts lands there.
	n=0
	while [ "$n" -lt 20 ]; do
		left=
		while read -r pid; do
			left=1
			echo "$pid" 2>/dev/null >"$cg/delta-agent/server/cgroup.procs" || true
		done <"$cg/cgroup.procs"
		[ -z "$left" ] && break
		n=$((n + 1))
	done
	if ! { echo +memory 2>/dev/null >"$cg/cgroup.subtree_control" &&
		echo +memory 2>/dev/null >"$cg/delta-agent/cgroup.subtree_control" &&
		echo +memory 2>/dev/null >"$cg/delta-agent/tasks/cgroup.subtree_control"; }; then
		echo "delta-agent-entrypoint: could not hand the memory controller to task cgroups; tasks share the container's memory limit" >&2
		return 0
	fi
	if [ "$(id -u)" = 0 ]; then
		# Moving the agent between platform/server and platform/tasks needs
		# platform/cgroup.procs; making its cgroup needs platform/tasks.
		chown platform:platform "$cg/delta-agent" "$cg/delta-agent/cgroup.procs" \
			"$cg/delta-agent/cgroup.subtree_control" "$cg/delta-agent/cgroup.threads" &&
			chown -R platform:platform "$cg/delta-agent/tasks" || {
			echo "delta-agent-entrypoint: could not give the task cgroups to the platform user; tasks share the container's memory limit" >&2
			return 0
		}
	fi
	echo "delta-agent-entrypoint: each task gets a cgroup of its own in $cg/delta-agent/tasks"
}

setup_task_cgroups
if [ "$(id -u)" = 0 ]; then
	# Root only splits the cgroup. Every command, serve included, runs as
	# the delta-agent user, without capabilities, and nothing it starts can
	# gain more (no setuid, no file capabilities): a --privileged container
	# would otherwise hand them to any setuid binary.
	exec setpriv --reuid=platform --regid=platform --init-groups --inh-caps=-all --no-new-privs -- "$0" "$@"
fi

if [ "$#" -eq 0 ]; then
	set -- serve
fi
if [ "$1" != "serve" ]; then
	exec delta-agent "$@"
fi
# What follows serve goes to it: `serve --log-level debug`.
shift

# Agent CLIs missing from the image go to ~/.local (NPM_CONFIG_PREFIX), on
# the volume, so this runs once. Antigravity CLI is a native binary installed
# there by its own script.
for agent in $(printf '%s' "${DELTA_AGENT_AGENTS:-}" | tr ',' ' '); do
	# OpenCode 2 is @opencode/cli: opencode-ai stopped at 1.x, older than
	# Delta Agent supports. An earlier start put that one on the volume; npm
	# will not install the new one over its link, so it goes first.
	if [ "$agent" = opencode ] && [ -d "${NPM_CONFIG_PREFIX:-$HOME/.local}/lib/node_modules/opencode-ai" ]; then
		echo "delta-agent-entrypoint: removing opencode-ai (OpenCode 1.x) for @opencode/cli"
		npm uninstall -g opencode-ai
	fi
	if command -v "$agent" >/dev/null 2>&1; then
		continue
	fi
	case "$agent" in
	claude) pkg=@anthropic-ai/claude-code ;;
	codex) pkg=@openai/codex ;;
	opencode) pkg=@opencode/cli ;;
	agy) pkg= ;;
	*)
		echo "delta-agent-entrypoint: unknown agent \"$agent\" in DELTA_AGENT_AGENTS (claude, codex, opencode, agy)" >&2
		exit 1
		;;
	esac
	if [ "$agent" = agy ]; then
		prefix="${NPM_CONFIG_PREFIX:-$HOME/.local}"
		mkdir -p "$prefix/bin"
		echo "delta-agent-entrypoint: installing agy (https://antigravity.google/cli/install.sh)"
		curl -fsSL https://antigravity.google/cli/install.sh | bash -s -- --dir "$prefix/bin"
		rm -rf "${HOME}/.cache/antigravity"
	else
		echo "delta-agent-entrypoint: installing $agent ($pkg)"
		npm install -g --no-audit --no-fund "$pkg"
	fi
done

selection="$(delta-agent paths)"
config="$(printf '%s\n' "$selection" | sed -n '1p')"
if [ ! -f "$config" ]; then
	# A new install: Delta Agent writes its commented default, agents run in
	# the built-in terminal host, since the image has no herdr, and cloned
	# repositories go on the projects volume.
	delta-agent config set runtime.backend=direct "git.projects_root=$HOME/projects" >/dev/null
	echo "delta-agent-entrypoint: wrote $config"
fi

# The container's network shape is its environment: these keys follow it
# on every start. Everything else in config.toml is yours to edit.
tls="${DELTA_AGENT_TLS:-}"
if [ -n "$tls" ]; then
	addr="${DELTA_AGENT_ADDR:-127.0.0.1:8789}"
	delta-agent config set \
		"server.addr=$addr" \
		"server.public_url=${DELTA_AGENT_PUBLIC_URL:-}" \
		"server.tls=$tls" \
		"server.https_addr=${DELTA_AGENT_HTTPS_ADDR:-:8443}" \
		"server.http_addr=${DELTA_AGENT_HTTP_ADDR-:8080}" \
		"server.acme_email=${DELTA_AGENT_ACME_EMAIL:-}" \
		"server.acme_ca=${DELTA_AGENT_ACME_CA:-}" \
		"server.tls_cert=${DELTA_AGENT_TLS_CERT:-}" \
		"server.tls_key=${DELTA_AGENT_TLS_KEY:-}" >/dev/null
else
	addr="${DELTA_AGENT_ADDR:-0.0.0.0:8789}"
	delta-agent config set \
		"server.addr=$addr" \
		"server.public_url=${DELTA_AGENT_PUBLIC_URL:-}" \
		"server.tls=" >/dev/null
fi

exec delta-agent serve "$@"
