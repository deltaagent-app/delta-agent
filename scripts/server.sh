#!/usr/bin/env bash
# Control the delta-agent server: start, stop, restart, status, logs.
#
# The server runs detached from the terminal. Output is appended to
# <data dir>/server.log and the pid is kept in <data dir>/delta-agent.pid.
# A server started outside this script (no pidfile) is still found through the
# pid its /api/health reports to local callers (an older server: through its
# listening port), so `stop` and `restart` work for it too.
#
# Usage:
#   scripts/server.sh start   [--build | --build-go] [--foreground] [--config PATH] [--addr ADDR]
#   scripts/server.sh stop    [--timeout SECONDS]
#   scripts/server.sh restart [--build | --build-go] [--timeout SECONDS] [--foreground] [--config PATH] [--addr ADDR]
#   scripts/server.sh status
#   scripts/server.sh logs [-f]
#
# Anything after `--` is passed to `delta-agent serve`.
#
# `--build` is the full `make build` (SPA + embed + binary); `--build-go` is the
# backend-only fast loop (`make build-go`), which leaves the embedded UI alone.
#
# These scripts are developer tools. Where `delta-agent service install` made a
# login service for this instance (the same config file), start, stop and
# restart go through it instead (`delta-agent service start|stop`), so the
# service keeps the server; --foreground, --addr and serve flags never do.
# With a build flag the service must run the binary that gets built: another
# binary stops the command before it builds or stops anything.
#
# `stop` sends SIGTERM and waits for the server to drain before it falls back
# to SIGKILL: 180 s by default, the server's own worst case (see
# STOP_TIMEOUT_DEFAULT). A stop that takes more than a few seconds is real
# work finishing, such as a git worktree create.
#
# Environment:
#   DELTA_AGENT_CONFIG    config file (default ~/.config/delta-agent/config.toml)
#   DELTA_AGENT_ADDR      listen address override
#   DELTA_AGENT_BIN       binary path (default <repo>/bin/delta-agent)
#   DELTA_AGENT_DATA_DIR  state directory (default: [storage] data_dir of the
#                      config, else $XDG_DATA_HOME/delta-agent)
#   DELTA_AGENT_LOG       log file (default <data dir>/server.log)
#   DELTA_AGENT_PIDFILE   pid file (default <data dir>/delta-agent.pid)
#   DELTA_AGENT_STOP_TIMEOUT  seconds `stop` waits before SIGKILL (default 180;
#                      --timeout overrides it)
set -euo pipefail

# STOP_TIMEOUT_DEFAULT is how long `stop` waits for a graceful exit before it
# sends SIGKILL. serve bounds its own shutdown by orchestrator.ShutdownGrace
# (2m30s): it cancels the starts in flight as soon as SIGTERM arrives, then
# HTTP shutdown and Orchestrator.Close wait on that same work against one
# deadline, so git can finish a worktree create and the cancelled start's
# final state write lands before SQLite closes. 180 s is the grace plus a
# 30 s margin for the short tail after it. SIGKILL before then cuts off
# exactly the work the grace protects. TestServerScriptOutwaitsShutdown
# (cmd/delta-agent) keeps this at or above ShutdownGrace.
STOP_TIMEOUT_DEFAULT=180
# STOP_PROGRESS_FIRST and STOP_PROGRESS_EVERY pace the progress lines a slow
# stop prints, in seconds.
STOP_PROGRESS_FIRST=5
STOP_PROGRESS_EVERY=15

ROOT="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
BIN="${DELTA_AGENT_BIN:-$ROOT/bin/delta-agent}"
CONFIG="${DELTA_AGENT_CONFIG:-}"
ADDR="${DELTA_AGENT_ADDR:-}"
# DATA_DIR, LOG_FILE and PID_FILE depend on the config file, which `start
# --config` may change; resolve_paths sets them.
DATA_DIR=""
LOG_FILE=""
PID_FILE=""
# BUILT is set once restart has built, so its start does not build again.
BUILT=""

usage() {
	cat <<'EOF'
Usage:
  scripts/server.sh start   [--build | --build-go] [--foreground] [--config PATH] [--addr ADDR]
  scripts/server.sh stop    [--timeout SECONDS]
  scripts/server.sh restart [--build | --build-go] [--timeout SECONDS] [--foreground] [--config PATH] [--addr ADDR]
  scripts/server.sh status
  scripts/server.sh logs [-f]

  start     start the server detached (or in the foreground with -f)
  stop      stop the server gracefully: SIGTERM, wait for it to drain,
            SIGKILL only once the timeout passes
  restart   stop, then start
  status    show pid, url, log and health
  logs      show the last 50 log lines (-f to follow)

  --build       run `make build`: rebuild the SPA into internal/api/dist,
                embed it, and build the binary (default for a rebuild)
  --build-go    run `make build-go`: backend only, fast loop; the embedded UI
                is left as it is
  --foreground  run in this terminal instead of detaching
  --config PATH config file passed to `delta-agent serve`
  --addr ADDR   listen address passed to `delta-agent serve`
  --timeout SECONDS
                how long stop waits for a graceful exit before SIGKILL
                (default 180, or DELTA_AGENT_STOP_TIMEOUT). The server drains
                in-flight starts, such as a git worktree create, for up to
                2m30s; SIGKILL cuts that work off. 0 kills at once.

  Without a build flag the binary is built only when it is missing (backend
  only). A stale embedded UI is reported as a warning.
  Anything after `--` is passed to `delta-agent serve`.
  Ctrl-C during a slow stop stops waiting and leaves the server draining.
EOF
}

die() {
	printf 'error: %s\n' "$*" >&2
	exit 1
}

config_path() { printf '%s\n' "$RESOLVED_CONFIG"; }

# Ask the binary to resolve both roots and TOML before opening logs or locks.
resolve_paths() {
	local selection
	build_binary none
	selection="$("$BIN" paths --config "$CONFIG")" || die "cannot select installation"
	RESOLVED_CONFIG="$(sed -n '1p' <<<"$selection")"
	DATA_DIR="$(sed -n '2p' <<<"$selection")"
	SERVER_ADDR="$(sed -n '3p' <<<"$selection")"
	[[ -n "$DATA_DIR" && -n "$RESOLVED_CONFIG" && -n "$SERVER_ADDR" ]] || die "invalid installation paths"
	LOG_FILE="${DELTA_AGENT_LOG:-$DATA_DIR/server.log}"
	local pidfile="$DATA_DIR/delta-agent.pid"
	PID_FILE="${DELTA_AGENT_PIDFILE:-$pidfile}"
}

server_addr() { printf '%s\n' "${ADDR:-$SERVER_ADDR}"; }

health_url() {
	local addr host port
	addr="$(server_addr)"
	host="${addr%:*}"
	port="${addr##*:}"
	case "$host" in
	"" | 0.0.0.0 | "*" | "::" | "[::]") host="127.0.0.1" ;;
	esac
	host="${host//[\[\]]/}"
	if [[ "$host" == *:* ]]; then
		host="[$host]"
	fi
	printf 'http://%s:%s/api/health\n' "$host" "$port"
}

base_url() {
	health_url | sed 's#/api/health$##'
}

http_code() {
	curl -s -o /dev/null --noproxy '*' --max-time 2 -w '%{http_code}' "$(health_url)" 2>/dev/null || true
}

# is_up is true when an HTTP server answers, even if herdr is still degraded.
is_up() {
	local code
	code="$(http_code)"
	[[ "$code" == 2?? || "$code" == 503 ]]
}

port_of_addr() {
	local addr
	addr="$(server_addr)"
	printf '%s\n' "${addr##*:}"
}

# port_pid names the owner of the listening port. It only works for a server
# that predates the pid in /api/health: the server now makes itself
# non-dumpable, so /proc/<pid>/fd is closed even to its own user and
# ss -p and lsof cannot see which process owns the socket.
port_pid() {
	local port="$1" pid=""
	if command -v ss >/dev/null 2>&1; then
		pid="$(ss -ltnpH "sport = :$port" 2>/dev/null | sed -n 's/.*pid=\([0-9][0-9]*\).*/\1/p' | head -n 1)"
	fi
	if [[ -z "$pid" ]] && command -v lsof >/dev/null 2>&1; then
		pid="$(lsof -t -iTCP:"$port" -sTCP:LISTEN 2>/dev/null | head -n 1)"
	fi
	[[ -n "$pid" ]] || return 1
	printf '%s\n' "$pid"
}

# port_listening reports whether anything listens on port. It needs no pid, so
# it also sees a socket that ss -p cannot attribute.
port_listening() {
	if command -v ss >/dev/null 2>&1; then
		[[ -n "$(ss -ltnH "sport = :$1" 2>/dev/null)" ]]
		return
	fi
	is_up
}

# health_pid prints the pid the server that answers on this instance's address
# reports in /api/health. The server tells only callers on its own host.
health_pid() {
	local pid
	# Keys are sorted, so the last "pid" is the top-level one.
	pid="$(curl -s --noproxy '*' --max-time 2 "$(health_url)" 2>/dev/null |
		sed -n 's/.*"pid":\([0-9][0-9]*\).*/\1/p' | head -n 1)" || true
	[[ -n "$pid" ]] || return 1
	printf '%s\n' "$pid"
}

# is_platform_pid rejects a recycled pid, a herdr session named "delta-agent", or
# a different delta-agent subcommand. An empty first argument means serve.
is_platform_pid() {
	local pid="$1" exe first="" name line
	[[ "$pid" =~ ^[1-9][0-9]*$ ]] || return 1
	if [[ -r "/proc/$pid/cmdline" ]]; then
		# Two NUL-delimited reads also work with Bash 3.2.
		{
			IFS= read -r -d '' exe || return 1
			IFS= read -r -d '' first || true
		} <"/proc/$pid/cmdline"
	else
		# BSD ps has both the kernel command name and the full command
		# line. Check both before trusting a pidfile or a health response.
		read -r name line < <(/bin/ps -ww -p "$pid" -o ucomm= -o command= 2>/dev/null) || return 1
		[[ "$name" == delta-agent ]] || return 1
		# The configured binary's path may contain spaces.
		case "$line" in
		"$BIN" | "$BIN "*) exe="$BIN" ;;
		*) exe="${line%% *}" ;;
		esac
		if [[ "$line" != "$exe" ]]; then
			first="${line#"$exe "}"
			first="${first%% *}"
		fi
	fi
	[[ "${exe##*/}" == delta-agent ]] || return 1
	case "${first:-serve}" in
	serve | --* | -*) return 0 ;;
	esac
	return 1
}

pidfile_pid() {
	[[ -r "$PID_FILE" ]] || return 1
	local pid
	pid="$(tr -dc '0-9' <"$PID_FILE" 2>/dev/null || true)"
	[[ -n "$pid" ]] || return 1
	printf '%s\n' "$pid"
}

# listener_pid finds the server that answers on this instance's address: the
# pid its health reports, else the owner of its port for an older server. Both
# name the process on this address, so a second instance on another address
# (its own config) is never picked.
listener_pid() {
	local pid
	if pid="$(health_pid)" && is_platform_pid "$pid"; then
		printf '%s\n' "$pid"
		return 0
	fi
	if pid="$(port_pid "$(port_of_addr)")" && is_platform_pid "$pid"; then
		printf '%s\n' "$pid"
		return 0
	fi
	return 1
}

running_pid() {
	local pid
	if pid="$(pidfile_pid)" && is_platform_pid "$pid"; then
		printf '%s\n' "$pid"
		return 0
	fi
	listener_pid
}

# ensure_go puts the Go toolchain on PATH for the build. A terminal opened
# before Go was added to the shell profile, or a non-interactive caller, may
# not have it; ask a fresh login shell, then try the usual install locations.
ensure_go() {
	command -v go >/dev/null 2>&1 && return 0
	local go_bin dir
	go_bin="$("${SHELL:-/bin/bash}" -lc 'command -v go' 2>/dev/null </dev/null | tail -n 1 || true)"
	if [[ "$go_bin" == /* && -x "$go_bin" ]]; then
		PATH="$(dirname -- "$go_bin"):$PATH"
		export PATH
		return 0
	fi
	for dir in ${GOROOT:+"$GOROOT/bin"} /usr/local/go/bin "$HOME/.local/go/bin" /usr/lib/go/bin "$HOME"/sdk/go*/bin; do
		if [[ -x "$dir/go" ]]; then
			PATH="$dir:$PATH"
			export PATH
			return 0
		fi
	done
	die "go not found on PATH, in a login shell, or in the usual install locations; cannot build $BIN"
}

# build_binary builds bin/delta-agent. Modes:
#   none  build only when the binary is missing (backend only)
#   go    `make build-go`: backend only, embedded UI untouched
#   full  `make build`: SPA -> internal/api/dist, embed, binary
build_binary() {
	local mode="$1"
	if [[ "$mode" == "none" ]]; then
		[[ -x "$BIN" ]] && return 0
		mode="go"
	fi
	local target="build-go"
	[[ "$mode" == "full" ]] && target="build"
	command -v make >/dev/null 2>&1 || die "make not found; cannot build $BIN"
	ensure_go
	printf 'building %s (make %s, %s)\n' "$BIN" "$target" "$(command -v go)"
	# Pass BIN so DELTA_AGENT_BIN is honoured; the Makefile's own default is
	# <repo>/bin/delta-agent.
	(cd "$ROOT" && make "$target" BIN="$BIN")
}

# stale_ui_source prints the newest UI input that is newer than the embedded
# bundle, so callers can warn that internal/api/dist is behind web/. The
# embedded files are gitignored, so a pull that touches web/src leaves a stale
# SPA in place while the binary and version look current.
stale_ui_source() {
	local dist="$ROOT/internal/api/dist/index.html" newer
	[[ -d "$ROOT/web/src" ]] || return 1
	if [[ ! -f "$dist" ]]; then
		printf '%s\n' "$ROOT/web/src"
		return 0
	fi
	newer="$({
		find "$ROOT/web/src" -type f -newer "$dist" -print -quit
		find "$ROOT/web" -maxdepth 1 -type f -newer "$dist" -print -quit
	} 2>/dev/null | head -n 1)"
	[[ -n "$newer" ]] || return 1
	printf '%s\n' "$newer"
}

warn_stale_ui() {
	local src
	src="$(stale_ui_source)" || return 0
	if [[ ! -f "$ROOT/internal/api/dist/index.html" ]]; then
		printf 'warning: internal/api/dist has no UI build; the server will report it as not built\n' >&2
	else
		printf 'warning: embedded UI is older than %s\n' "${src#"$ROOT"/}" >&2
	fi
	printf '         run `make build` (or scripts/restart.sh --build) to rebuild the SPA and the binary\n' >&2
}

# service_json prints `delta-agent service status --json` for the login
# service that serves this instance's config file, and fails when none does.
service_json() {
	[[ -x "$BIN" ]] || return 1
	# A binary from before `delta-agent service` would serve on that command.
	"$BIN" help 2>/dev/null | grep -q 'delta-agent service' || return 1
	local json
	json="$("$BIN" service status --json --config "$(config_path)" 2>/dev/null)" || true
	[[ "$json" == *'"installed": true'* ]] || return 1
	printf '%s\n' "$json"
}

# json_field prints one top-level field of service_json's output.
json_field() {
	sed -n -e "s/^  \"$1\": \"\(.*\)\",\{0,1\}\$/\1/p" \
		-e "s/^  \"$1\": \([^\",]*\),\{0,1\}\$/\1/p" | head -n 1
}

# service_binary_state says how the binary the login service runs relates to
# $BIN: `same` or `other`.
service_binary_state() {
	local svc_bin
	svc_bin="$(json_field binary <<<"$1")"
	if [[ -z "$svc_bin" || "$svc_bin" == "$BIN" || "$svc_bin" -ef "$BIN" ]]; then
		printf 'same\n'
	else
		printf 'other\n'
	fi
}

# service_install_command prints the command that puts the login service on
# $BIN.
service_install_command() {
	printf '%q service install --name %q --config %q\n' "$BIN" "$(json_field name <<<"$1")" "$(config_path)"
}

# require_service_binary refuses a build the login service would not run: the
# old binary would come back up under a message that says it was rebuilt. A
# service on another checkout or an installed binary is not moved here, since
# a worktree's build must not take over the live server by itself.
require_service_binary() {
	local svc
	svc="$(service_json)" || return 0
	[[ "$(service_binary_state "$svc")" == other ]] || return 0
	printf 'error: the login service %s runs %s, not %s, so this build would not go live; nothing was built or stopped\n' \
		"$(json_field unit <<<"$svc")" "$(json_field binary <<<"$svc")" "$BIN" >&2
	printf '  to move the service to this binary, run this, then build again:\n    %s\n' "$(service_install_command "$svc")" >&2
	printf '  to only build, run `make build`; to rebuild what the service runs, use the checkout it was built in\n' >&2
	exit 1
}

# service_start hands the start to the login service.
service_start() {
	local svc="$1" state
	state="$(service_binary_state "$svc")"
	if [[ "$state" != same ]]; then
		printf 'warning: the login service runs %s, not %s; to move it:\n  %s\n' \
			"$(json_field binary <<<"$svc")" "$BIN" "$(service_install_command "$svc")" >&2
	fi
	printf 'the login service %s serves this instance; starting it\n' "$(json_field unit <<<"$svc")"
	"$BIN" service start --config "$(config_path)"
}

# print_sign_in_link repeats the one-time link the server wrote to the log
# after the byte offset $1: on a first start it makes an operator token, and a
# detached server has no terminal to print its link to.
print_sign_in_link() {
	local link
	link="$(tail -c "+$(($1 + 1))" "$LOG_FILE" 2>/dev/null |
		grep -oE 'https?://[^[:space:]"]+/#token=pll_[A-Za-z0-9_-]+' | tail -n 1)" || true
	[[ -n "$link" ]] || return 0
	printf '\nOpen this link once to sign your browser in:\n  %s\n' "$link"
	printf '`delta-agent token url` prints another.\n'
}

acquire_lock() {
	[[ -n "${LOCKED:-}" ]] && return 0
	mkdir -p "$DATA_DIR"
	command -v flock >/dev/null 2>&1 || return 0
	exec 9>"$DATA_DIR/server.lock"
	flock -w 15 9 || die "another server command is running (lock timed out; a stop may be waiting for the server to drain)"
	LOCKED=1
}

cmd_start() {
	local build="none" foreground=0
	local -a serve_args=()
	while (($#)); do
		case "$1" in
		-b | --build) build="full" ;;
		--build-go) build="go" ;;
		-f | --foreground) foreground=1 ;;
		--config)
			(($# >= 2)) || die "--config requires a path"
			CONFIG="$2"
			shift
			;;
		--addr)
			(($# >= 2)) || die "--addr requires an address"
			ADDR="$2"
			shift
			;;
		--) shift; serve_args+=("$@"); break ;;
		-h | --help)
			usage
			return 0
			;;
		*) die "unknown option: $1 (use -- to pass flags to delta-agent serve)" ;;
		esac
		shift
	done

	command -v curl >/dev/null 2>&1 || die "curl is required"
	resolve_paths

	local pid
	if pid="$(running_pid)"; then
		printf 'delta-agent already running (pid %s)\n  url  %s\n' "$pid" "$(base_url)"
		return 0
	fi
	if is_up; then
		die "something answers on $(base_url) but its pid could not be identified; refusing to start a second server"
	fi

	local through_service=0 svc
	if ((!foreground)) && [[ -z "$ADDR" ]] && ((${#serve_args[@]} == 0)); then
		through_service=1
	fi
	if [[ "$build" != none ]] && ((through_service)); then
		require_service_binary
	fi
	# A restart built already, before it stopped the server.
	[[ -n "$BUILT" ]] || build_binary "$build"
	warn_stale_ui

	if ((through_service)) && svc="$(service_json)"; then
		service_start "$svc"
		return
	fi
	acquire_lock

	local -a args=(serve)
	args+=(--config "$RESOLVED_CONFIG")
	[[ -n "$ADDR" ]] && args+=(--addr "$ADDR")
	if ((${#serve_args[@]})); then args+=("${serve_args[@]}"); fi

	if ((foreground)); then
		printf 'starting delta-agent in the foreground at %s\n' "$(base_url)"
		exec "$BIN" "${args[@]}" 9>&-
	fi

	mkdir -p "$DATA_DIR"
	touch "$LOG_FILE"
	local log_offset
	log_offset="$(wc -c <"$LOG_FILE")"
	printf 'starting delta-agent...\n'
	if command -v setsid >/dev/null 2>&1; then
		setsid "$BIN" "${args[@]}" >>"$LOG_FILE" 2>&1 </dev/null 9>&- &
	else
		nohup "$BIN" "${args[@]}" >>"$LOG_FILE" 2>&1 </dev/null 9>&- &
	fi
	# setsid execs in place here (a background job of a script is no process
	# group leader), so this is usually the server. A setsid that forked
	# exits at once, and is_platform_pid then rejects it.
	local launched=$!

	# Nothing answered before the launch, so the server that answers now is
	# the one just started. Prefer the pid it reports; the launched pid
	# covers a binary that predates the pid in /api/health.
	local i listener
	for ((i = 0; i < 60; i++)); do
		if is_up && listener="$(listener_pid || { is_platform_pid "$launched" && printf '%s\n' "$launched"; })"; then
			printf '%s\n' "$listener" >"$PID_FILE"
			printf 'delta-agent running (pid %s)\n  url  %s\n  log  %s\n  pid  %s\n' \
				"$listener" "$(base_url)" "$LOG_FILE" "$PID_FILE"
			print_sign_in_link "$log_offset"
			return 0
		fi
		sleep 0.25
	done

	# Still alive but not answering: a long database migration runs before
	# the server listens. Keep it and its pidfile, so `stop` can end it.
	if is_platform_pid "$launched"; then
		printf '%s\n' "$launched" >"$PID_FILE"
		printf 'error: delta-agent (pid %s) is running but does not answer at %s yet\n' "$launched" "$(base_url)" >&2
		tail -n 20 "$LOG_FILE" >&2 2>/dev/null || true
		printf '  it may still be starting: `scripts/server.sh status` shows when it answers, `scripts/server.sh stop` stops it\n' >&2
		return 1
	fi

	printf 'error: server did not come up at %s\n' "$(base_url)" >&2
	tail -n 40 "$LOG_FILE" >&2 2>/dev/null || true
	if listener="$(listener_pid)"; then
		kill "$listener" 2>/dev/null || true
	fi
	rm -f "$PID_FILE"
	return 1
}

# stop_timeout checks a stop deadline and prints it as plain decimal seconds.
stop_timeout() {
	[[ "$1" =~ ^[0-9]+$ ]] || die "stop timeout must be whole seconds, not '$1'"
	printf '%s\n' "$((10#$1))"
}

# stop_interrupted runs on Ctrl-C while stop waits. The server already has
# SIGTERM and finishes its drain on its own; the pidfile is kept (and written
# for a server found without one, whose listener is closed by now) so a later
# `stop` still finds it.
stop_interrupted() {
	local pid="$1"
	printf '%s\n' "$pid" >"$PID_FILE" 2>/dev/null || true
	printf '\ninterrupted: delta-agent (pid %s) is still shutting down and exits once it has drained\n' "$pid" >&2
	printf '  scripts/server.sh status shows when it is gone; scripts/server.sh stop --timeout 0 kills it now\n' >&2
	exit 130
}

# now_us prints wall-clock microseconds. $SECONDS only ticks on whole seconds,
# which would cut a short --timeout by up to one; bash before 5.0 has no
# EPOCHREALTIME and falls back to it.
now_us() {
	if [[ -n "${EPOCHREALTIME:-}" ]]; then
		printf '%s\n' "${EPOCHREALTIME/[.,]/}"
	else
		printf '%s\n' "$((SECONDS * 1000000))"
	fi
}

# wait_exit waits up to timeout seconds for pid to exit after SIGTERM and
# reports progress while the server drains. It fails when the process is still
# there at the deadline. STOP_ELAPSED holds the whole seconds it waited.
STOP_ELAPSED=0
wait_exit() {
	local pid="$1" timeout="$2" start now next=$STOP_PROGRESS_FIRST
	start="$(now_us)"
	STOP_ELAPSED=0
	# pid is all digits (is_platform_pid), so expanding it here is safe.
	# shellcheck disable=SC2064
	trap "stop_interrupted $pid" INT
	while kill -0 "$pid" 2>/dev/null; do
		now="$(now_us)"
		STOP_ELAPSED=$(((now - start) / 1000000))
		if ((now - start >= timeout * 1000000)); then
			trap - INT
			return 1
		fi
		if ((STOP_ELAPSED >= next)); then
			if ((next == STOP_PROGRESS_FIRST)); then
				printf '  still shutting down after %ss: in-flight starts (a git worktree create, final state writes) drain first\n' "$STOP_ELAPSED"
				printf '  SIGKILL at %ss; Ctrl-C stops waiting and leaves it draining\n' "$timeout"
			else
				printf '  still shutting down after %ss (SIGKILL at %ss)\n' "$STOP_ELAPSED" "$timeout"
			fi
			next=$((STOP_ELAPSED + STOP_PROGRESS_EVERY))
		fi
		sleep 0.1
	done
	trap - INT
	now="$(now_us)"
	STOP_ELAPSED=$(((now - start) / 1000000))
	return 0
}

cmd_stop() {
	local timeout="${DELTA_AGENT_STOP_TIMEOUT:-$STOP_TIMEOUT_DEFAULT}"
	while (($#)); do
		case "$1" in
		--timeout)
			(($# >= 2)) || die "--timeout requires a number of seconds"
			timeout="$2"
			shift
			;;
		-h | --help)
			usage
			return 0
			;;
		*) die "unknown option: $1" ;;
		esac
		shift
	done
	timeout="$(stop_timeout "$timeout")" || exit 1

	acquire_lock
	local svc
	if svc="$(service_json)" && [[ "$(json_field running <<<"$svc")" == true ]]; then
		# systemd or launchd waits for the drain itself (TimeoutStopSec,
		# ExitTimeOut); --timeout does not apply.
		printf 'the login service %s runs this instance; stopping it\n' "$(json_field unit <<<"$svc")"
		"$BIN" service stop --config "$(config_path)"
		rm -f "$PID_FILE"
		return
	fi
	local pid
	if ! pid="$(running_pid)"; then
		if is_up; then
			die "delta-agent answers on $(base_url) but its pid could not be identified; stop it manually"
		fi
		printf 'delta-agent is not running\n'
		rm -f "$PID_FILE"
		return 0
	fi

	printf 'stopping delta-agent (pid %s)...\n' "$pid"
	kill -TERM "$pid" 2>/dev/null || true
	local how="stopped"
	if ! wait_exit "$pid" "$timeout"; then
		if ((timeout == 0)); then
			printf 'sending SIGKILL (stop timeout 0)\n'
		else
			printf 'delta-agent did not exit within %ss; sending SIGKILL (work still draining is cut off)\n' "$timeout"
		fi
		kill -KILL "$pid" 2>/dev/null || true
		how="killed"
	elif ((STOP_ELAPSED >= STOP_PROGRESS_FIRST)); then
		how="stopped after ${STOP_ELAPSED}s"
	fi
	local i
	# Wait for the process and its listening socket to go before returning.
	for ((i = 0; i < 50; i++)); do
		if ! kill -0 "$pid" 2>/dev/null && ! port_listening "$(port_of_addr)"; then
			break
		fi
		sleep 0.1
	done
	rm -f "$PID_FILE"
	printf 'delta-agent %s\n' "$how"
}

cmd_restart() {
	local build="none" through_service=1
	local -a passthrough=() stop_args=()
	while (($#)); do
		case "$1" in
		-b | --build) build="full"; shift ;;
		--build-go) build="go"; shift ;;
		--timeout)
			(($# >= 2)) || die "--timeout requires a number of seconds"
			# Check it now: a bad value must not wait for the build.
			stop_timeout "$2" >/dev/null || exit 1
			stop_args+=(--timeout "$2")
			shift 2
			;;
		# Stop must target the same instance that start will launch.
		--config | --addr)
			(($# >= 2)) || die "$1 requires a value"
			if [[ "$1" == --config ]]; then CONFIG="$2"; else ADDR="$2"; fi
			passthrough+=("$1" "$2")
			shift 2
			;;
		-f | --foreground) through_service=0; passthrough+=("$1"); shift ;;
		--)
			(($# == 1)) || through_service=0
			passthrough+=("$@")
			break
			;;
		*) passthrough+=("$1"); shift ;;
		esac
	done
	resolve_paths
	# Build before stopping so a failed build leaves the running server alone.
	if [[ "$build" != "none" ]]; then
		if ((through_service)) && [[ -z "$ADDR" ]]; then
			require_service_binary
		fi
		build_binary "$build"
		BUILT=1
		# cmd_start learns that this binary is meant to go live.
		if [[ "$build" == full ]]; then
			passthrough=(--build ${passthrough[@]+"${passthrough[@]}"})
		else
			passthrough=(--build-go ${passthrough[@]+"${passthrough[@]}"})
		fi
	fi
	# Bash 3.2 with nounset treats an empty array as unset.
	cmd_stop ${stop_args[@]+"${stop_args[@]}"}
	cmd_start ${passthrough[@]+"${passthrough[@]}"}
}

# commits_behind prints how many commits this checkout has that the build of
# version $1 lacks, and fails when it has none or does not know that build.
commits_behind() {
	local ref n
	# 1.4.3-dev.3+g1a2b3c4.dirty names its commit; a release only its tag.
	ref="$(sed -n 's/.*+g\([0-9a-f]\{7,40\}\)\(\.dirty\)\{0,1\}$/\1/p' <<<"$1")"
	[[ -n "$ref" ]] || ref="v${1%+dirty}"
	n="$(git -C "$ROOT" rev-list --count "$ref..HEAD" -- 2>/dev/null)" || return 1
	((n > 0)) || return 1
	printf '%s\n' "$n"
}

cmd_status() {
	local pid running=0
	if pid="$(running_pid)"; then
		running=1
		printf 'delta-agent: running (pid %s)\n' "$pid"
	else
		printf 'delta-agent: stopped\n'
	fi
	printf '  url  %s\n' "$(base_url)"
	printf '  log  %s\n' "$LOG_FILE"
	printf '  pid  %s\n' "$PID_FILE"
	local svc
	if svc="$(service_json)"; then
		local state=stopped
		[[ "$(json_field running <<<"$svc")" == true ]] && state="running"
		printf '  service %s (%s; `delta-agent service status` says more)\n' "$(json_field unit <<<"$svc")" "$state"
		if [[ "$(service_binary_state "$svc")" != same ]]; then
			printf '  binary  the service runs %s, not %s; to move it:\n       %s\n' \
				"$(json_field binary <<<"$svc")" "$BIN" "$(service_install_command "$svc")"
		fi
	fi

	# The embedded SPA is gitignored, so it can be older than the checkout
	# while the binary and its version look current.
	local stale
	if stale="$(stale_ui_source)"; then
		printf '  ui   stale: %s is newer than internal/api/dist/index.html\n' "${stale#"$ROOT"/}"
		printf '       run `make build` to refresh the embedded SPA\n'
	fi

	local code body version behind rebuild='; run scripts/restart.sh --build'
	# A service on another binary is moved first, as printed above.
	[[ -z "${svc:-}" || "$(service_binary_state "$svc")" != other ]] || rebuild=""
	code="$(http_code)"
	if [[ "$code" == 200 ]]; then
		body="$(curl -s --noproxy '*' --max-time 2 "$(health_url)" 2>/dev/null || true)"
		version="$(printf '%s' "$body" | sed -n 's/.*"version":"\([^"]*\)".*/\1/p')"
		if [[ -n "$version" ]]; then
			printf '  health ok (version %s)\n' "$version"
			if behind="$(commits_behind "$version")"; then
				printf '  version  the server is %s commit(s) behind this checkout%s\n' "$behind" "$rebuild"
			fi
		else
			printf '  health ok\n'
		fi
	elif [[ "$code" == 503 ]]; then
		printf '  health degraded (the runtime, herdr or the terminal host, is unavailable)\n'
	elif ((running)); then
		printf '  health not answering (http %s)\n' "${code:-000}"
	fi

	((running)) || return 1
}

cmd_logs() {
	local follow=0
	case "${1:-}" in
	-f | --follow) follow=1 ;;
	"") ;;
	*) die "unknown option: $1" ;;
	esac
	if [[ ! -f "$LOG_FILE" ]]; then
		printf 'no log file at %s\n' "$LOG_FILE"
		return 0
	fi
	if ((follow)); then
		tail -n 50 -F "$LOG_FILE"
	else
		tail -n 50 "$LOG_FILE"
	fi
}

command="${1:-}"
shift || true
case "$command" in stop|status|logs) resolve_paths ;; esac
case "$command" in
start) cmd_start "$@" ;;
stop) cmd_stop "$@" ;;
restart) cmd_restart "$@" ;;
status) cmd_status ;;
logs) cmd_logs "$@" ;;
"" | -h | --help | help) usage ;;
*)
	printf 'unknown command: %s\n\n' "$command" >&2
	usage >&2
	exit 2
	;;
esac
