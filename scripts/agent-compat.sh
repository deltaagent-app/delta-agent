#!/usr/bin/env bash
# Tries the latest release of each agent CLI against Delta Agent.
#
# Delta Agent reads the screens and private files of Claude Code, Codex,
# OpenCode and Antigravity CLI (docs/compatibility.md). This script is what
# the scheduled pipeline job `agent-compat` runs, so a release that breaks
# Delta Agent is found here before a user meets it:
#
#   1. installs the latest release of each CLI into a private prefix (npm
#      releases, with OpenCode 2 as @opencode/cli: opencode-ai stopped at
#      1.x; Antigravity CLI through its official install script);
#   2. runs the recorded-screen and parser tests (internal/prompt, termhost,
#      vt, transcript, agentcheck), and the compatibility matrix check;
#   3. asks each installed CLI for its version and sign-in, as first-run
#      setup and doctor do (AGENTCHECK_LIVE=1), failing output Delta Agent can
#      no longer read, and notes a version outside the tested range;
#   4. runs scripts/smoke.sh on the built-in terminal host for each agent in
#      AGENT_COMPAT_SMOKE whose sign-in the environment provides;
#   5. writes a report, and when a step failed or a release is newer than
#      tested, files a GitLab issue (or adds a note to the open one with the
#      same title).
#
# Usage: scripts/agent-compat.sh [claude] [codex] [opencode] [agy]   (default: all)
#
# Environment:
#   AGENT_COMPAT_INSTALL=0      use the CLIs already on PATH instead of
#                               installing the latest releases.
#   AGENT_COMPAT_PREFIX=<dir>   where to install them (default: a temp dir).
#   AGENT_COMPAT_SMOKE="claude codex"
#                               the agents to run the smoke test with (none by
#                               default: it spends tokens). Each needs its
#                               sign-in in the environment: claude
#                               ANTHROPIC_API_KEY or CLAUDE_CODE_OAUTH_TOKEN;
#                               codex OPENAI_API_KEY (the script signs it in);
#                               opencode a provider key it reads itself, with
#                               SMOKE_MODEL naming the model when needed;
#                               agy GEMINI_API_KEY or GOOGLE_API_KEY, or a
#                               sign-in kept in its own home.
#   AGENT_COMPAT_REPORT=<file>  where to write the report (default
#                               agent-compat-report.md in the checkout).
#   AGENT_COMPAT_ISSUE_TOKEN    a GitLab token with the api scope (a project
#                               access token, Reporter or above) that files
#                               the issue. Without it the issue is only
#                               printed. The project and API come from GitLab
#                               CI's CI_API_V4_URL and CI_PROJECT_ID.
#   AGENT_COMPAT_LABELS         the issue's labels (default "agent-compat").
#
# Exit status: 0 when every step passed (a newer release that passed is
# reported, not failed), 1 when a step failed.
set -uo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "${ROOT}"

AGENTS=("$@")
[[ ${#AGENTS[@]} -eq 0 ]] && AGENTS=(claude codex opencode agy)
REPORT="${AGENT_COMPAT_REPORT:-${ROOT}/agent-compat-report.md}"
LABELS="${AGENT_COMPAT_LABELS:-agent-compat}"
WORK="$(mktemp -d /tmp/platform-agent-compat-XXXXXX)"
trap 'rm -rf "${WORK}"' EXIT

say() { printf '\n\033[1m== %s\033[0m\n' "$*"; }
warn() { printf '\033[33m%s\033[0m\n' "$*" >&2; }

package_of() {
  case "$1" in
    claude) echo "@anthropic-ai/claude-code" ;;
    codex) echo "@openai/codex" ;;
    opencode) echo "@opencode/cli" ;;
    *) return 1 ;;
  esac
}

known_agent() {
  case "$1" in
    claude|codex|opencode|agy) return 0 ;;
    *) return 1 ;;
  esac
}

for agent in "${AGENTS[@]}"; do
  known_agent "${agent}" || { warn "unknown agent ${agent} (claude, codex, opencode, agy)"; exit 2; }
done

# Results: one line per step, "<status>\t<step>\t<detail>".
RESULTS="${WORK}/results"
: >"${RESULTS}"
failed=0
record() { # status step detail
  printf '%s\t%s\t%s\n' "$1" "$2" "$3" >>"${RESULTS}"
  [[ "$1" == "fail" ]] && failed=1
  return 0
}
# run_step <name> <log> <command...>: runs a step, keeps its log, records it.
run_step() {
  local name="$1" log="$2"
  shift 2
  say "${name}"
  if "$@" >"${log}" 2>&1; then
    tail -n 5 "${log}"
    record pass "${name}" ""
    return 0
  fi
  tail -n 40 "${log}"
  record fail "${name}" "$(grep -E -- '--- FAIL|FAIL|Error|error:' "${log}" | head -n 5 | tr '\n' ' ' | cut -c1-300)"
  return 1
}

# --- 1. the CLIs -------------------------------------------------------------

install_agy() { # dir
  local dir="$1"
  mkdir -p "${dir}"
  curl -fsSL https://antigravity.google/cli/install.sh | bash -s -- --dir "${dir}"
  rm -rf "${HOME}/.cache/antigravity"
}

if [[ "${AGENT_COMPAT_INSTALL:-1}" != "0" ]]; then
  PREFIX="${AGENT_COMPAT_PREFIX:-${WORK}/npm}"
  packages=()
  install_agy_cli=0
  for agent in "${AGENTS[@]}"; do
    case "${agent}" in
      agy) install_agy_cli=1 ;;
      *) packages+=("$(package_of "${agent}")@latest") ;;
    esac
  done
  if [[ ${#packages[@]} -gt 0 ]]; then
    # A reused prefix may hold opencode-ai (OpenCode 1.x), whose opencode link
    # npm will not replace with @opencode/cli's.
    if [[ -d "${PREFIX}/lib/node_modules/opencode-ai" ]]; then
      npm uninstall -g --prefix "${PREFIX}" opencode-ai >/dev/null
    fi
    run_step "install the latest npm agents (${AGENTS[*]})" "${WORK}/install.log" \
      npm install -g --prefix "${PREFIX}" --no-audit --no-fund "${packages[@]}"
  fi
  if [[ "${install_agy_cli}" -eq 1 ]]; then
    run_step "install the latest agy" "${WORK}/install-agy.log" install_agy "${PREFIX}/bin"
  fi
  export PATH="${PREFIX}/bin:${PATH}"
fi

# --- 2. recorded screens and parsers -----------------------------------------

run_step "recorded screens and parsers" "${WORK}/unit.log" \
  go test -count=1 ./internal/prompt ./internal/termhost ./internal/vt ./internal/transcript ./internal/agentcheck

# --- 3. each CLI's version and sign-in ---------------------------------------

for agent in "${AGENTS[@]}"; do
  command -v "${agent}" >/dev/null || record fail "${agent} installed" "${agent} is not on PATH"
done
run_step "versions and sign-in" "${WORK}/live.log" \
  env AGENTCHECK_LIVE=1 AGENTCHECK_KINDS="${AGENTS[*]}" \
  go test -count=1 -v -run '^TestLiveAgentCLIs$' ./internal/agentcheck
VERSIONS="${WORK}/versions"
grep -o 'agent-version [a-z]* [^ ]* [a-z]*' "${WORK}/live.log" | awk '{print $2"\t"$3"\t"$4}' >"${VERSIONS}" || true

# --- 4. a real task on the built-in host -------------------------------------

for agent in ${AGENT_COMPAT_SMOKE:-}; do
  case "${agent}" in
    claude)
      if [[ -z "${ANTHROPIC_API_KEY:-}${CLAUDE_CODE_OAUTH_TOKEN:-}" ]]; then
        record skip "smoke ${agent}" "no ANTHROPIC_API_KEY or CLAUDE_CODE_OAUTH_TOKEN"
        continue
      fi
      ;;
    codex)
      if [[ -z "${OPENAI_API_KEY:-}" ]]; then
        record skip "smoke ${agent}" "no OPENAI_API_KEY"
        continue
      fi
      printenv OPENAI_API_KEY | codex login --with-api-key >/dev/null 2>&1 \
        || { record fail "smoke ${agent}" "codex login --with-api-key failed"; continue; }
      ;;
    opencode|agy) ;;
    *) record skip "smoke ${agent}" "unknown agent"; continue ;;
  esac
  SMOKE_BACKEND=direct SMOKE_KEEP_DIR="${ROOT}/agent-compat-smoke" \
    run_step "smoke ${agent}" "${WORK}/smoke-${agent}.log" scripts/smoke.sh "${agent}" basic || true
done

# --- 5. report ---------------------------------------------------------------

new_versions=()
while IFS=$'\t' read -r kind version compat; do
  [[ "${compat}" == "new" || "${compat}" == "old" ]] && new_versions+=("${kind} ${version} (${compat})")
done <"${VERSIONS}"

{
  printf '# Agent CLI compatibility run\n\n'
  printf -- '- Delta Agent: %s\n' "$(git describe --tags --always --dirty 2>/dev/null || echo unknown)"
  printf -- '- When: %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  [[ -n "${CI_PIPELINE_URL:-}" ]] && printf -- '- Pipeline: %s\n' "${CI_PIPELINE_URL}"
  printf '\n## Versions\n\n| Agent | Version | Against the tested range |\n| --- | --- | --- |\n'
  while IFS=$'\t' read -r kind version compat; do
    printf '| %s | %s | %s |\n' "${kind}" "${version}" "${compat}"
  done <"${VERSIONS}"
  printf '\n## Steps\n\n| Result | Step | Detail |\n| --- | --- | --- |\n'
  while IFS=$'\t' read -r status step detail; do
    printf '| %s | %s | %s |\n' "${status}" "${step}" "${detail//|/\\|}"
  done <"${RESULTS}"
  printf '\nTo support a release outside the tested range: record its screens (Capture screen '
  printf 'on a task, or `herdr agent read <pane> --source visible --format ansi`), add them to '
  printf '`internal/prompt/testdata` and `fixtures.json`, raise `Verified` in `internal/agentcheck`, '
  printf 'and run `make compat` (docs/compatibility.md).\n'
} >"${REPORT}"
say "report (${REPORT})"
cat "${REPORT}"

if [[ "${failed}" -eq 0 && ${#new_versions[@]} -eq 0 ]]; then
  exit 0
fi

if [[ "${failed}" -ne 0 ]]; then
  failing="$(awk -F'\t' '$1=="fail"{print $2}' "${RESULTS}" | paste -sd, - | sed 's/,/, /g')"
  title="Agent CLI compatibility broke: ${failing}"
else
  title="Agent CLI release newer than tested: $(printf '%s, ' "${new_versions[@]}" | sed 's/, $//')"
fi
# A title names what failed and the versions, so the next run of the same
# release adds a note to the same issue rather than filing another.
versions_line="$(awk -F'\t' '{printf "%s %s, ", $1, $2}' "${VERSIONS}" | sed 's/, $//')"
[[ -n "${versions_line}" && "${failed}" -ne 0 ]] && title="${title} (${versions_line})"
title="${title:0:250}"

if [[ -z "${AGENT_COMPAT_ISSUE_TOKEN:-}" || -z "${CI_API_V4_URL:-}" || -z "${CI_PROJECT_ID:-}" ]]; then
  say "issue (not filed: AGENT_COMPAT_ISSUE_TOKEN, CI_API_V4_URL and CI_PROJECT_ID are needed)"
  printf '%s\n' "${title}"
  exit "${failed}"
fi

api="${CI_API_V4_URL}/projects/${CI_PROJECT_ID}"
existing="$(curl -fsS --get -H "PRIVATE-TOKEN: ${AGENT_COMPAT_ISSUE_TOKEN}" \
  --data-urlencode "state=opened" --data-urlencode "labels=${LABELS}" \
  --data-urlencode "in=title" --data-urlencode "search=${title}" "${api}/issues" |
  python3 -I -c 'import json,sys
want=sys.argv[1]
for issue in json.load(sys.stdin):
    if issue.get("title")==want:
        print(issue["iid"]); break' "${title}")" || existing=""

if [[ -n "${existing}" ]]; then
  say "adding a note to issue #${existing}"
  curl -fsS -o /dev/null -H "PRIVATE-TOKEN: ${AGENT_COMPAT_ISSUE_TOKEN}" \
    --data-urlencode "body@${REPORT}" "${api}/issues/${existing}/notes" \
    || warn "could not add the note"
else
  say "filing: ${title}"
  curl -fsS -o /dev/null -H "PRIVATE-TOKEN: ${AGENT_COMPAT_ISSUE_TOKEN}" \
    --data-urlencode "title=${title}" --data-urlencode "labels=${LABELS}" \
    --data-urlencode "description@${REPORT}" "${api}/issues" \
    || warn "could not file the issue"
fi
exit "${failed}"
