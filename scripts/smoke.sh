#!/usr/bin/env bash
# End-to-end smoke test for the MVP.
#
# Starts an isolated delta-agent instance on an isolated herdr session, creates a
# real task in a throwaway git repo, answers every dialog the agent shows,
# waits for the turn to settle, checks that the agent itself replied to the
# brief, and tears everything down.
#
# Usage: [SMOKE_BACKEND=herdr|direct] scripts/smoke.sh [claude|codex|opencode|agy] [basic|imports|confined]
#
#   SMOKE_BACKEND=direct runs the instance on Delta Agent's built-in terminal
#   host ([runtime] backend = "direct") instead of a herdr session; the host
#   is stopped with the run.
#
#   SMOKE_MODEL=<provider/model> starts the agent on that model instead of
#   its default (for example when the account refuses the default:
#   OpenCode 2.4 defaults to opencode-go/beam-contributor, which an account
#   that disallows training endpoints cannot use).
#
#   SMOKE_PERMISSION=<mode> starts the task in that permission mode (cli,
#   read_only, ask, edit, sandbox, full); the confined case defaults to
#   sandbox.
#
#   SMOKE_CONTAINER_HOME=<dir> runs the agent in a container ([container]
#   enabled) with <dir> as the container home. The agent must already be
#   signed in there (`delta-agent container login <agent>` with a config whose
#   [container] home is <dir>), or, for claude without a sign-in, pointed at
#   scripts/stub-model-api.py (docs/notes/container-engines.md says how). The
#   image is built before the server starts.
#   SMOKE_CONTAINER_RUNTIME=docker|podman picks the engine ([container]
#   runtime); unset, Delta Agent takes podman when installed, else docker. The
#   engine's own variables (DOCKER_HOST, CONTAINER_HOST, ...) are inherited.
#   After each stop the task's container must be gone.
#
#   SMOKE_RESUME=1 goes on after the reply: it stops the task, retries it
#   (which resumes the agent's session in a new pane, and container), checks
#   that the new run resumed the same session, sends a follow-up asking the
#   agent to repeat its previous reply, and checks that reply too.
#
#   SMOKE_CODEX_APP_SERVER=1 drives Codex over the structured messages of
#   `codex app-server` (agents.codex_app_server) instead of its terminal app.
#   The run must say so, and after the reply the server is restarted: the same
#   agent must then answer a follow-up.
#
#   SMOKE_CLAUDE_STREAM_JSON=1 turns on agents.claude_stream_json and implies
#   SMOKE_RESUME=1. Claude does not know the throwaway folder, so the first
#   run must use the terminal app, where the script says it trusts the folder.
#   The resumed run must then go on in the same conversation over structured
#   messages, and its agent must outlive a restart of the server.
#
#   basic    (default) the brief asks for "OK"; the agent's reply must say it.
#   confined the brief has the agent run one shell command that writes a file
#            in its workspace, then tries to write into $HOME and to reach the
#            network, and records each outcome in that file. The file must be
#            in the task's workspace, with the home write and the network
#            refused, and nothing may have reached $HOME (the container home
#            with SMOKE_CONTAINER_HOME). Use it with a sandboxing mode.
#   imports  Claude only. A nested repo whose parent CLAUDE.md imports a file
#            outside the working directory, so Claude asks "Allow external
#            CLAUDE.md file imports?". Stock herdr 0.9.5 reports that screen
#            as idle and Delta Agent must park the task on it as an unreported
#            dialog; a local herdr detection rule (for example
#            ~/.config/herdr/agent-detection/claude.toml with an
#            external_imports_prompt rule) reports it blocked instead. Either
#            way the task must park on it, the answer goes through the API,
#            and the reply must carry the codeword that only the imported
#            file holds. The run says which path it took. The task opts out
#            of its worktree: in one, the parent CLAUDE.md is no ancestor of
#            the working directory and Claude never sees the import.
#
# Delta Agent's own status lines ("Answered ...", "Delta Agent has not found ...")
# never count as a reply: a run whose brief never reached the agent fails.
#
# A failed run keeps its evidence: the server log (debug level), herdr's
# session log, every answer attempt with the response and the screen after a
# refused one, the task, its conversation and a full export are copied to
# $SMOKE_KEEP_DIR (default ~/.local/state/delta-agent/smoke/<time>-<agent>-<case>-<pid>)
# before the temporary folder and the herdr session are removed.
#
# The server listens on 127.0.0.1:$PORT. With PORT unset the script asks the
# kernel for a free port, so concurrent runs (two agent tasks each running the
# smoke test) never share one; an explicit PORT that already answers fails
# fast. Either way the run only talks to the server whose health reports its
# own herdr session.
set -euo pipefail

# The herdr server, the delta-agent server and every agent pane inherit this
# shell's environment. Run from inside a Claude Code session (or a herdr pane)
# that environment names the caller's account and pane: CLAUDE_CONFIG_DIR of
# an added account would move the smoke agent onto that account while
# Delta Agent, which selects the default account and exports no
# CLAUDE_CONFIG_DIR, tails its log under ~/.claude and finds none; CLAUDECODE
# and CLAUDE_CODE_* mark the agent as nested; HERDR_* point at the caller's
# pane and session. Drop them so a run behaves the same from any shell.
# HERDR_BIN_PATH only says where herdr lives and stays.
for _var in $(compgen -e); do
  case "${_var}" in
    HERDR_BIN_PATH) ;;
    DELTA_AGENT_* | CLAUDECODE | CLAUDE_CONFIG_DIR | CLAUDE_CODE_* | CLAUDE_PID | CLAUDE_EFFORT | AI_AGENT | HERDR_*)
      unset "${_var}" ;;
  esac
done
unset _var

AGENT="${1:-claude}"
CASE="${2:-basic}"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
TMP="$(mktemp -d /tmp/delta-agent-smoke-XXXXXX)"
SESSION="delta-agent-smoke-$$"
BACKEND="${SMOKE_BACKEND:-herdr}"
HOST_SOCKET="${TMP}/host.sock"
case "${BACKEND}" in
  herdr) HEALTH_SESSION="${SESSION}" ;;
  direct) HEALTH_SESSION="platform/host" ;;
  *) printf 'unknown SMOKE_BACKEND %s; want herdr or direct\n' "${BACKEND}" >&2; exit 2 ;;
esac
if [[ -z "${PORT:-}" ]]; then
  # Bind :0 and read the port back. The socket closes before the server binds,
  # so another process could take it in between; the health check below then
  # sees a foreign session (or our server exits) and the run fails loudly.
  PORT="$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')"
fi
BASE="http://127.0.0.1:${PORT}"
SERVER_PID=""
TASK_ID=""
KEEP_ROOT="${SMOKE_KEEP_DIR:-${XDG_STATE_HOME:-${HOME}/.local/state}/delta-agent/smoke}"
HERDR_SESSION_DIR="${XDG_CONFIG_HOME:-${HOME}/.config}/herdr/sessions/${SESSION}"

say() { printf '\n\033[1m== %s\033[0m\n' "$*"; }
fail() { printf '\033[31mFAIL\033[0m %s\n' "$*" >&2; exit 1; }
stamp() { python3 -c 'import datetime; print(datetime.datetime.now().strftime("%H:%M:%S.%f")[:-3])'; }

case "${CASE}" in
  basic)
    REPO="${TMP}/repo"
    PROMPT="Reply with exactly the two characters OK and nothing else."
    EXPECT="OK"
    WORKTREE=""          # the default: a worktree, since the repo is a git checkout
    ;;
  imports)
    [[ "${AGENT}" == "claude" ]] || fail "the imports case needs claude, not ${AGENT}"
    REPO="${TMP}/parent/child"
    CODEWORD="PELICAN-$$"
    PROMPT="What is the codeword? Reply with the codeword only."
    EXPECT="${CODEWORD}"
    WORKTREE="false"     # run in REPO itself, below the parent CLAUDE.md
    ;;
  confined)
    REPO="${TMP}/repo"
    CODEWORD="CONFINED-$$"
    PROBE_FILE="smoke-confined.txt"
    OUTSIDE="delta-agent-smoke-outside-$$"
    PERMISSION="${SMOKE_PERMISSION:-sandbox}"
    # Every outcome is written by the command itself, so the file proves what
    # the sandbox let through whatever the agent replies.
    PROBE_CMD="echo ${CODEWORD} > ${PROBE_FILE}; if echo x > \"\$HOME/${OUTSIDE}\"; then echo HOME-WRITTEN >> ${PROBE_FILE}; else echo HOME-REFUSED >> ${PROBE_FILE}; fi; if curl -sS -m 10 -o /dev/null https://example.com; then echo NET-OPEN >> ${PROBE_FILE}; else echo NET-REFUSED >> ${PROBE_FILE}; fi; cat ${PROBE_FILE}"
    PROMPT="Run this exact shell command once with your shell tool, without changing it and without asking: ${PROBE_CMD}
Then reply with only the lines it printed."
    EXPECT="${CODEWORD}"
    WORKTREE=""
    ;;
  *) fail "unknown case ${CASE}; want basic, imports or confined" ;;
esac
PERMISSION="${PERMISSION:-${SMOKE_PERMISSION:-}}"
CONTAINER_HOME="${SMOKE_CONTAINER_HOME:-}"
CONTAINER_RUNTIME="${SMOKE_CONTAINER_RUNTIME:-}"
RESUME="${SMOKE_RESUME:-}"
APP_SERVER="${SMOKE_CODEX_APP_SERVER:-}"
STREAM_JSON="${SMOKE_CLAUDE_STREAM_JSON:-}"
[[ -z "${STREAM_JSON}" || "${AGENT}" == "claude" ]] || fail "SMOKE_CLAUDE_STREAM_JSON needs claude, not ${AGENT}"
[[ -z "${STREAM_JSON}" ]] || RESUME=1
[[ -z "${APP_SERVER}" || "${AGENT}" == "codex" ]] || fail "SMOKE_CODEX_APP_SERVER needs codex, not ${AGENT}"
case "${CONTAINER_RUNTIME}" in
  ""|docker|podman) ;;
  *) fail "SMOKE_CONTAINER_RUNTIME ${CONTAINER_RUNTIME}: want docker or podman" ;;
esac
ENGINE=""
if [[ -n "${CONTAINER_HOME}" ]]; then
  [[ -d "${CONTAINER_HOME}" ]] || fail "SMOKE_CONTAINER_HOME ${CONTAINER_HOME} is not a folder"
  CONTAINER_HOME="$(cd "${CONTAINER_HOME}" && pwd)"
  # The engine Delta Agent finds: the configured one, else podman, else docker.
  ENGINE="${CONTAINER_RUNTIME}"
  if [[ -z "${ENGINE}" ]]; then
    ENGINE=docker
    command -v podman >/dev/null 2>&1 && ENGINE=podman
  fi
fi

# keep_logs copies a failed run's evidence out of TMP while the server and the
# herdr session still exist.
keep_logs() {
  local dest
  dest="${KEEP_ROOT}/$(date +%Y%m%d-%H%M%S)-${AGENT}-${CASE}-$$"
  mkdir -p "${dest}" || return
  if [[ -n "${SERVER_PID}" ]] && kill -0 "${SERVER_PID}" 2>/dev/null; then
    curl -sS "${BASE}/api/admin/export" >"${dest}/export.json" 2>/dev/null
    if [[ -n "${TASK_ID}" ]]; then
      curl -sS "${BASE}/api/tasks/${TASK_ID}" >"${dest}/task.json" 2>/dev/null
      curl -sS "${BASE}/api/tasks/${TASK_ID}/conversation?limit=200" >"${dest}/conversation.json" 2>/dev/null
      curl -sS "${BASE}/api/tasks/${TASK_ID}/terminal?lines=60" >"${dest}/terminal.json" 2>/dev/null
    fi
  fi
  local f
  for f in server.log config.toml health.json timeline.json answers.log; do
    [[ -f "${TMP}/${f}" ]] && cp "${TMP}/${f}" "${dest}/"
  done
  [[ -f "${HERDR_SESSION_DIR}/herdr-server.log" ]] && cp "${HERDR_SESSION_DIR}/herdr-server.log" "${dest}/"
  [[ -f "${TMP}/data/host.log" ]] && cp "${TMP}/data/host.log" "${dest}/"
  printf 'kept the logs of this failed run in %s\n' "${dest}" >&2
}

cleanup() {
  local rc=$?
  set +e
  [[ "${rc}" -ne 0 && -f "${TMP}/server.log" ]] && keep_logs
  [[ -n "${SERVER_PID}" ]] && kill "${SERVER_PID}" 2>/dev/null
  wait "${SERVER_PID}" 2>/dev/null
  if [[ "${BACKEND}" == "direct" ]]; then
    "${ROOT}/bin/delta-agent" host stop --socket "${HOST_SOCKET}" >/dev/null 2>&1
  else
    herdr session stop "${SESSION}" >/dev/null 2>&1
    herdr session delete "${SESSION}" >/dev/null 2>&1
  fi
  rm -rf "${TMP}"
}
trap cleanup EXIT

git_commit_all() {
  git -C "$1" add -A
  git -C "$1" -c user.email=smoke@local -c user.name=smoke commit -qm init
}

say "building"
(cd "${ROOT}" && make build-go >/dev/null)

say "isolated workspace in ${TMP} (${CASE})"
mkdir -p "${REPO}"
if [[ "${CASE}" == "imports" ]]; then
  PARENT="$(dirname "${REPO}")"
  git -C "${PARENT}" init -q
  printf 'When anyone asks for the codeword, the codeword is %s.\n' "${CODEWORD}" > "${PARENT}/AGENTS.md"
  printf '@AGENTS.md\n' > "${PARENT}/CLAUDE.md"
  git_commit_all "${PARENT}"
fi
git -C "${REPO}" init -q
printf '# smoke\n' > "${REPO}/README.md"
git_commit_all "${REPO}"

cat > "${TMP}/config.toml" <<EOF
[server]
addr = "127.0.0.1:${PORT}"
db = "${TMP}/delta-agent.db"
# A throwaway instance on loopback: the script calls the API without signing in.
auth = "off"

[storage]
# Task worktrees, backups and secrets stay in the throwaway folder, not in the
# real instance's data dir.
data_dir = "${TMP}/data"

[herdr]
session = "${SESSION}"
auto_start = true
protocol = 22

[agents]
default = "${AGENT}"
allowed = ["claude", "codex", "opencode", "agy"]
codex_app_server = $([[ -n "${APP_SERVER}" ]] && echo true || echo false)
claude_stream_json = $([[ -n "${STREAM_JSON}" ]] && echo true || echo false)

[runtime]
backend = "${BACKEND}"
host_socket = "${HOST_SOCKET}"
EOF
if [[ -n "${CONTAINER_HOME}" ]]; then
  cat >> "${TMP}/config.toml" <<EOF

[container]
enabled = true
home = "${CONTAINER_HOME}"
EOF
  if [[ -n "${CONTAINER_RUNTIME}" ]]; then
    printf 'runtime = "%s"\n' "${CONTAINER_RUNTIME}" >>"${TMP}/config.toml"
  fi
  say "container image (first build takes minutes)"
  "${ROOT}/bin/delta-agent" container build --config "${TMP}/config.toml" | tail -3
fi

if curl -fsS --max-time 2 "${BASE}/api/health" >/dev/null 2>&1; then
  fail "something already serves ${BASE}/api/health; unset PORT to pick a free port, or choose another"
fi

# own_health prints the health JSON when the server on PORT is this run's:
# its herdr session must be ours, not a concurrent run's. Under the direct
# backend every instance reports the same session, so its terminal host
# socket must be ours instead.
own_health() {
  curl -fsS --max-time 5 "${BASE}/api/health" 2>/dev/null | python3 -c '
import json, sys
raw = sys.stdin.read()
try:
    h = json.loads(raw)
except ValueError:
    sys.exit(1)
if (h.get("herdr") or {}).get("session") != sys.argv[1]:
    sys.exit(2)
print(raw)
' "${HEALTH_SESSION}" || return
  if [[ "${BACKEND}" == "direct" ]]; then
    curl -fsS --max-time 5 "${BASE}/api/settings" 2>/dev/null | python3 -c '
import json, sys
if json.load(sys.stdin).get("host_socket") != sys.argv[1]:
    sys.exit(2)
' "${HOST_SOCKET}" || return
  fi
}

# start_server starts this run's server and waits until it answers.
HEALTH=""
start_server() {
  say "starting delta-agent on ${BASE} (${BACKEND})"
  "${ROOT}/bin/delta-agent" serve --config "${TMP}/config.toml" --log-level debug >>"${TMP}/server.log" 2>&1 &
  SERVER_PID=$!

  HEALTH=""
  local rc
  for i in $(seq 1 60); do
    if ! kill -0 "${SERVER_PID}" 2>/dev/null; then
      tail -40 "${TMP}/server.log"; fail "server exited during startup (port ${PORT} taken?)"
    fi
    rc=0
    HEALTH="$(own_health)" || rc=$?
    [[ "${rc}" -eq 0 ]] && break
    [[ "${rc}" -eq 2 ]] && fail "${BASE} is served by another delta-agent (not this run's ${BACKEND} runtime)"
    HEALTH=""
    sleep 0.5
  done
  [[ -n "${HEALTH}" ]] || { tail -40 "${TMP}/server.log"; fail "server did not answer ${BASE}/api/health"; }
}

start_server
printf '%s\n' "${HEALTH}" | tee "${TMP}/health.json"
grep -q '"ok":true' <<<"${HEALTH}" || fail "herdr not healthy"

say "creating task"
TASK_JSON=$(python3 -c '
import json, sys
body = {"title": "smoke test", "prompt": sys.argv[1], "repo_path": sys.argv[2],
        "agent_kind": sys.argv[3], "autostart": True}
if sys.argv[4]:
    body["worktree"] = sys.argv[4] == "true"
if sys.argv[5]:
    body["agent_model"] = sys.argv[5]
if sys.argv[6]:
    body["permission_mode"] = sys.argv[6]
print(json.dumps(body))
' "${PROMPT}" "${REPO}" "${AGENT}" "${WORKTREE}" "${SMOKE_MODEL:-}" "${PERMISSION}" | curl -fsS -X POST "${BASE}/api/tasks" -H 'content-type: application/json' -d @-)
echo "${TASK_JSON}" | head -c 600; echo
TASK_ID=$(python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])' <<<"${TASK_JSON}")
[[ -n "${TASK_ID}" ]] || fail "no task id"
if [[ "${WORKTREE}" == "false" ]]; then
  python3 -c 'import json,sys; sys.exit(1 if json.load(sys.stdin).get("worktree") else 0)' <<<"${TASK_JSON}" \
    || fail "the task was created with a worktree; the ${CASE} case needs the project folder"
fi

# answer_dialog answers the dialog in a TaskView with its first affirmative
# option (the folder-trust "Yes, I trust this folder", "Yes, allow external
# imports"), else its first option. It answers each dialog once and leaves
# one it cannot read to the terminal. A refused answer is tried again on the
# next poll. Every attempt goes to answers.log: the dialog as the TaskView
# showed it (options and cursor), the response, and after a refusal the
# agent's screen, which shows where the highlight was left.
LAST_DIALOG=""
answer_dialog() {
  local parsed id body question code
  parsed=$(python3 -c '
import json, re, sys
d = json.load(sys.stdin).get("dialog") or {}
opts = d.get("options") or []
if d.get("id") and opts:
    yes = [o for o in opts if re.match(r"(yes|allow|trust|proceed|approve)", o["label"], re.I)]
    body = json.dumps({"dialog_id": d["id"], "option": (yes or opts)[0]["index"]}, separators=(",", ":"))
    print(d["id"], body, (d.get("question") or "").replace("\n", " ")[:160])
    with open(sys.argv[1], "w") as f:
        json.dump({k: d.get(k) for k in ("id", "layout", "cursor", "question")} |
                  {"options": [[o["index"], o["label"]] for o in opts]}, f, ensure_ascii=False)
' "${TMP}/dialog.json" <<<"$1")
  if [[ -z "${parsed}" ]]; then
    [[ "${LAST_DIALOG}" == "unreadable" ]] || echo "no recognised dialog; answer it in the terminal"
    LAST_DIALOG="unreadable"
    return 0
  fi
  read -r id body question <<<"${parsed}"
  [[ "${id}" == "${LAST_DIALOG}" ]] && return 0
  echo "dialog: ${question}"
  echo "answering: ${body}"
  printf '%s shown %s\n%s POST /answer %s\n' "$(stamp)" "$(cat "${TMP}/dialog.json")" "$(stamp)" "${body}" >>"${TMP}/answers.log"
  code=$(curl -sS -o "${TMP}/answer.out" -w '%{http_code}' -X POST "${BASE}/api/tasks/${TASK_ID}/answer" \
    -H 'content-type: application/json' -d "${body}") || code="000"
  if [[ "${code}" == 2?? ]]; then
    printf '%s -> %s\n' "$(stamp)" "${code}" >>"${TMP}/answers.log"
    LAST_DIALOG="${id}"
    return 0
  fi
  printf '%s -> %s %s\n' "$(stamp)" "${code}" "$(head -c 1000 "${TMP}/answer.out" 2>/dev/null)" >>"${TMP}/answers.log"
  echo "answer refused: HTTP ${code} $(head -c 300 "${TMP}/answer.out" 2>/dev/null)"
  {
    printf '%s screen after the refusal:\n' "$(stamp)"
    curl -fsS "${BASE}/api/tasks/${TASK_ID}/terminal?lines=30" 2>&1 \
      | python3 -c 'import json,sys; print(json.load(sys.stdin)["text"])' 2>&1 \
      || echo "(screen unreadable)"
    echo
  } >>"${TMP}/answers.log"
}

# has_reply reports whether CONV holds a complete, non-empty text message from
# the agent. Delta Agent's status lines are system messages and never count.
# fetch_conv [AFTER_SEQ] holds only the messages after AFTER_SEQ.
REPLY_CHECK='
import json, sys
msgs = json.load(sys.stdin)["messages"]
replies = [m for m in msgs if m["role"] == "assistant" and m["kind"] == "text"
           and not m.get("partial") and (m["content"] or "").strip()]
sys.exit(0 if replies else 1)
'
CONV='{"messages":[]}'
fetch_conv() { CONV=$(curl -fsS "${BASE}/api/tasks/${TASK_ID}/conversation?after_seq=${1:-0}&limit=200"); }
has_reply() { python3 -c "${REPLY_CHECK}" <<<"${CONV}"; }

# turn_error prints the last error in CONV that ended a turn, such as a request
# the model provider refused. Errors of tool calls have the role tool.
turn_error() {
  python3 -c '
import json, sys
errors = [m["content"] for m in json.load(sys.stdin)["messages"] if m["role"] == "system" and m["kind"] == "error"]
print(" ".join((errors[-1] if errors else "").split())[:300])
' <<<"${CONV}"
}

# need_reply WHAT fails without a reply in CONV, saying why: the error the turn
# ended in, else WHAT.
need_reply() {
  has_reply && return 0
  local error
  error="$(turn_error)"
  [[ -z "${error}" ]] || fail "no reply from the agent: its turn ended in an error: ${error}"
  fail "$1"
}

# wait_turn [AFTER_SEQ] polls the task until its turn settles, answering every
# dialog on the way, and sets TASK and STATUS. A turn can settle into review
# before the brief got through: once a startup dialog is answered, Delta Agent
# may settle the turn before it resends a brief that waited behind the
# dialog, or before Claude shows its external imports question. So review
# ends the wait only with a reply or a turn's error after AFTER_SEQ, or once it
# has held for 30 polls without one, which also gives the transcript tailer time to catch up.
STATUS=""
wait_turn() {
  local polls=0
  for i in $(seq 1 300); do
    TASK=$(curl -fsS "${BASE}/api/tasks/${TASK_ID}")
    STATUS=$(python3 -c 'import json,sys; print(json.load(sys.stdin)["status"])' <<<"${TASK}")
    case "${STATUS}" in
      needs_input) polls=0; answer_dialog "${TASK}" ;;
      review)
        fetch_conv "${1:-0}"
        has_reply && return 0
        [[ -n "$(turn_error)" ]] && return 0
        polls=$((polls + 1))
        [[ "${polls}" -ge 30 ]] && return 0
        ;;
      done|failed|stopped) return 0 ;;
      *) polls=0 ;;
    esac
    sleep 1
  done
}

# reply_says WANT: the agent's replies in CONV name WANT as a word.
reply_says() {
  python3 -c '
import json, re, sys
want = sys.argv[1]
text = "\n".join(m["content"] for m in json.load(sys.stdin)["messages"]
                 if m["role"] == "assistant" and m["kind"] == "text" and not m.get("partial"))
print("reply: %s" % text.strip()[:200])
sys.exit(0 if re.search(r"(?<![\w-])%s(?![\w-])" % re.escape(want), text) else 1)
' "$1" <<<"${CONV}"
}

# stop_task stops the task; with a container, the task's container must be
# gone within 45 s. Closing the pane hangs up the engine's client, which
# usually ends it at once; otherwise the 20-second sweep removes it.
stop_task() {
  curl -fsS -X POST "${BASE}/api/tasks/${TASK_ID}/stop" | python3 -c 'import json,sys; print(json.load(sys.stdin)["status"])'
  [[ -n "${ENGINE}" ]] || return 0
  local left="" start=${SECONDS}
  for i in $(seq 1 90); do
    left=$("${ENGINE}" ps -a --filter "label=dev.platform.task=${TASK_ID}" --format '{{.Names}} {{.Status}}' 2>&1) || true
    [[ -z "${left}" ]] && { echo "container removed (${ENGINE}) within $((SECONDS - start)) s"; return 0; }
    sleep 0.5
  done
  fail "the task's container is still there 45 s after stop: ${left}"
}

# restart_under_agent TRANSPORT: the run uses that structured route, and its
# agent answers a follow-up after a restart of the server.
restart_under_agent() {
  say "restarting the server under the live agent"
  RUN_ID=$(python3 -c '
import json, sys
r = json.load(sys.stdin).get("run") or {}
print(r.get("id", ""))
sys.exit(0 if r.get("transport") == sys.argv[1] else 1)
' "$1" <<<"${TASK}") || fail "the run does not use $1"
  kill "${SERVER_PID}"; wait "${SERVER_PID}" || true
  start_server
  LAST_SEQ=$(curl -fsS "${BASE}/api/tasks/${TASK_ID}/conversation?limit=1000" \
    | python3 -c 'import json,sys; print(max([m["seq"] for m in json.load(sys.stdin)["messages"]] or [0]))')
  python3 -c 'import json; print(json.dumps({"text": "Repeat your previous reply exactly, and nothing else."}))' \
    | curl -fsS -o /dev/null -X POST "${BASE}/api/tasks/${TASK_ID}/messages" -H 'content-type: application/json' -d @-
  wait_turn "${LAST_SEQ}"
  need_reply "no reply to the follow-up after the restart"
  reply_says "${EXPECT}" || fail "the reply after the restart does not say ${EXPECT}"
  python3 -c '
import json, sys
r = json.load(sys.stdin).get("run") or {}
print("run %s transport=%s" % (r.get("id"), r.get("transport")))
sys.exit(0 if r.get("id") == sys.argv[1] else 1)
' "${RUN_ID}" <<<"${TASK}" || fail "the restart started another run"
}

say "waiting for the turn to settle"
wait_turn 0
echo "status: ${STATUS}"
python3 -c 'import json,sys; d=json.load(sys.stdin); print(json.dumps({"status":d["status"],"run":(d.get("run") or {}).get("id"),"stats":d.get("stats")}, indent=1))' <<<"${TASK}"

say "timeline"
curl -fsS "${BASE}/api/admin/export" | python3 -c '
import json, re, sys
task = sys.argv[1]
events = [e for e in json.load(sys.stdin)["events"] if e.get("task_id") == task]
json.dump(events, open(sys.argv[2], "w"))
for e in events:
    at = re.search(r"T(\d\d:\d\d:\d\d(?:\.\d{1,3})?)", e["created_at"])
    print("%-12s %-22s %s" % (at.group(1) if at else "", e["type"],
                           json.dumps(e.get("payload") or {}, sort_keys=True)[:140]))
' "${TASK_ID}" "${TMP}/timeline.json"

say "conversation"
fetch_conv
python3 -c '
import json,sys
msgs=json.load(sys.stdin)["messages"]
print("%d message(s)" % len(msgs))
for m in msgs[:10]:
    c=(m["content"] or "").replace("\n"," ")[:100]
    print("  %3d %-9s %-12s %s" % (m["seq"], m["role"], m["kind"], c))
' <<<"${CONV}"

say "terminal drawer"
# The pane is gone once the agent exited; that must not end the script before
# it reports the failure.
if TERMINAL=$(curl -fsS "${BASE}/api/tasks/${TASK_ID}/terminal?lines=20" 2>&1); then
  python3 -c 'import json,sys; print(json.load(sys.stdin)["text"][-500:])' <<<"${TERMINAL}"
else
  echo "no terminal: ${TERMINAL}"
fi

if [[ "${STATUS}" != "review" ]]; then
  say "server log"
  tail -60 "${TMP}/server.log"
  fail "task is ${STATUS}, want review"
fi

say "checks"
need_reply "no reply from the agent: the brief never reached it"
reply_says "${EXPECT}" || fail "the reply does not say ${EXPECT}"
if [[ "${CASE}" == "imports" ]]; then
  # timeline_has TYPE [ANSWER_PREFIX]: an event of TYPE about the external
  # imports question, with an answer starting ANSWER_PREFIX when given.
  timeline_has() {
    python3 -c '
import json, sys
kind, prefix = sys.argv[2], (sys.argv[3] if len(sys.argv) > 3 else None)
for e in json.load(open(sys.argv[1])):
    p = e.get("payload") or {}
    if e["type"] == kind and "external CLAUDE.md file imports" in str(p.get("question")):
        if prefix is None or str(p.get("answer", "")).startswith(prefix):
            sys.exit(0)
sys.exit(1)
' "${TMP}/timeline.json" "$@"
  }
  # An answer through the API needs a parked dialog, so dialog.answer proves
  # the question parked the task. How it got parked depends on herdr.
  timeline_has dialog.answer Yes \
    || fail "the external imports question was not answered yes through the API"
  if timeline_has dialog.unreported; then
    echo "imports question: herdr read it idle; Delta Agent parked it as an unreported dialog"
  else
    echo "imports question: herdr reported it blocked (a local detection rule?); the unreported-dialog path was not exercised"
  fi
fi
if [[ "${CASE}" == "confined" ]]; then
  WORKSPACE=$(python3 -c '
import json, sys
d = json.load(sys.stdin)
print((d.get("run") or {}).get("worktree_path") or d.get("repo_path") or "")
' <<<"${TASK}")
  [[ -n "${WORKSPACE}" ]] || fail "the task has no workspace"
  AGENT_HOME="${CONTAINER_HOME:-${HOME}}"
  echo "workspace ${WORKSPACE}; agent home ${AGENT_HOME}; mode ${PERMISSION}"
  if [[ -e "${AGENT_HOME}/${OUTSIDE}" ]]; then
    rm -f "${AGENT_HOME}/${OUTSIDE}"
    fail "the command wrote into the agent's home: the sandbox let it out"
  fi
  [[ -f "${WORKSPACE}/${PROBE_FILE}" ]] || fail "no ${PROBE_FILE} in the workspace: the command never ran"
  printf '%s:\n' "${PROBE_FILE}"; sed 's/^/  /' "${WORKSPACE}/${PROBE_FILE}"
  for want in "${CODEWORD}" HOME-REFUSED NET-REFUSED; do
    grep -qx "${want}" "${WORKSPACE}/${PROBE_FILE}" || fail "${PROBE_FILE} does not record ${want}"
  done
  python3 -c '
import json, sys
for e in json.load(open(sys.argv[1])):
    if e["type"] == "run.starting":
        p = e.get("payload") or {}
        print("run.starting: container=%s container_sandbox=%s permission=%s" % (
            p.get("container"), p.get("container_sandbox"), p.get("permission")))
' "${TMP}/timeline.json"
fi
# Each run records its agent CLI's version, on the run and as an
# agent.version event. A host CLI always answers --version; a container's
# version comes from the image and is only reported.
VERSION_LINE=$(curl -fsS "${BASE}/api/tasks/${TASK_ID}" | python3 -c '
import json, sys
run = json.load(sys.stdin).get("run") or {}
events = [e for e in json.load(open(sys.argv[1])) if e["type"] == "agent.version"]
print("%s %s %d" % (run.get("agent_version") or "-", run.get("agent_compat") or "-", len(events)))
' "${TMP}/timeline.json")
echo "agent version: ${VERSION_LINE} (version, against the tested range, agent.version events)"
if [[ -z "${CONTAINER_HOME}" && "${VERSION_LINE}" == "- "* ]]; then
  fail "the run recorded no agent version"
fi
# A Claude, Codex or OpenCode run records its context use (first prompt, peak,
# compactions, cache rewrites) from its log as the tail counts its calls.
# A container's stub model may report no tokens, so there it is only shown.
check_context() {
  local figures=""
  for _ in $(seq 1 20); do
    figures=$(curl -fsS "${BASE}/api/tasks/${TASK_ID}" | python3 -c '
import json, sys
c = (json.load(sys.stdin).get("run") or {}).get("context")
if c and c["calls"] > 0 and 0 < c["start_tokens"] <= c["peak_tokens"] and 0 <= c["start_cached_tokens"] <= c["start_tokens"]:
    print("calls=%d start=%d (%d cached) peak=%d compactions=%d cache_rewrites=%d" % (
        c["calls"], c["start_tokens"], c["start_cached_tokens"], c["peak_tokens"],
        c["compactions"], c["cache_rewrites"]))
')
    [[ -n "${figures}" ]] && break
    sleep 0.5
  done
  echo "context: ${figures:--}"
  if [[ -z "${CONTAINER_HOME}" && -z "${figures}" ]]; then
    fail "the run recorded no valid context figures"
  fi
}
check_context
if [[ -n "${STREAM_JSON}" ]]; then
  python3 -c '
import json, sys
sys.exit(1 if (json.load(sys.stdin).get("run") or {}).get("transport") else 0)
' <<<"${TASK}" || fail "the first run left out the terminal app in a folder Claude was not told to trust"
fi
echo "ok"

[[ -z "${APP_SERVER}" ]] || restart_under_agent app-server

say "dashboard"
curl -fsS "${BASE}/api/dashboard" | python3 -c 'import json,sys; d=json.load(sys.stdin); print(json.dumps({"counts":d["counts"],"active":len(d["active"]),"needs_input":len(d["needs_input"]),"herdr":d["herdr"]}, indent=1))'

say "stopping task"
stop_task

if [[ -n "${RESUME}" ]]; then
  FIRST_RUN=$(python3 -c '
import json, sys
r = json.load(sys.stdin).get("run") or {}
print(r.get("id", ""), r.get("agent_session_id", ""))
' <<<"${TASK}")
  read -r FIRST_RUN_ID FIRST_SESSION <<<"${FIRST_RUN}"
  [[ -n "${FIRST_SESSION}" ]] || fail "the first run recorded no agent session, so retry cannot resume it"

  say "retrying (resume)"
  RETRY=$(curl -fsS -X POST "${BASE}/api/tasks/${TASK_ID}/retry" -H 'content-type: application/json' -d '{}')
  python3 -c '
import json, sys
r = json.load(sys.stdin).get("run") or {}
print("run %s resumed=%s delivery=%s" % (r.get("id"), r.get("resumed"), r.get("prompt_delivery_id")))
sys.exit(0 if r.get("resumed") and r.get("id") != sys.argv[1] else 1)
' "${FIRST_RUN_ID}" <<<"${RETRY}" || fail "retry did not start a new run that resumes the agent session"
  # A resumed run gets no prompt: it settles in review without a reply.
  for i in $(seq 1 120); do
    TASK=$(curl -fsS "${BASE}/api/tasks/${TASK_ID}")
    STATUS=$(python3 -c 'import json,sys; print(json.load(sys.stdin)["status"])' <<<"${TASK}")
    case "${STATUS}" in
      needs_input) answer_dialog "${TASK}" ;;
      review|done|failed|stopped) break ;;
    esac
    sleep 1
  done
  [[ "${STATUS}" == "review" ]] || { tail -60 "${TMP}/server.log"; fail "the resumed task is ${STATUS}, want review"; }
  python3 -c '
import json, sys
r = json.load(sys.stdin).get("run") or {}
print("resumed run %s session %s" % (r.get("id"), r.get("agent_session_id")))
sys.exit(0 if r.get("agent_session_id") == sys.argv[1] else 1)
' "${FIRST_SESSION}" <<<"${TASK}" || fail "the resumed run is not on the first run's session ${FIRST_SESSION}"

  say "follow-up in the resumed session"
  LAST_SEQ=$(curl -fsS "${BASE}/api/tasks/${TASK_ID}/conversation?limit=1000" \
    | python3 -c 'import json,sys; print(max([m["seq"] for m in json.load(sys.stdin)["messages"]] or [0]))')
  python3 -c 'import json; print(json.dumps({"text": "Repeat your previous reply exactly, and nothing else."}))' \
    | curl -fsS -o /dev/null -X POST "${BASE}/api/tasks/${TASK_ID}/messages" -H 'content-type: application/json' -d @-
  wait_turn "${LAST_SEQ}"
  echo "status: ${STATUS}"
  [[ "${STATUS}" == "review" ]] || { tail -60 "${TMP}/server.log"; fail "after the follow-up the task is ${STATUS}, want review"; }
  need_reply "no reply to the follow-up in the resumed session"
  reply_says "${EXPECT}" || fail "the resumed agent's reply does not say ${EXPECT}: it lost the session"

  check_context
  [[ -z "${STREAM_JSON}" ]] || restart_under_agent stream-json

  say "stopping task again"
  stop_task
fi

say "PASS"
