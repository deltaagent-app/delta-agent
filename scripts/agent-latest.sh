#!/usr/bin/env bash
# Looks up the newest release of each agent CLI and writes it, with today's
# date, to internal/prompt/testdata/latest.json. `make compat-latest` runs
# this and then `make compat`, which puts the versions in the README's table
# and says which of them Delta Agent was tested with.
#
# The sources are those the CLIs install from: npm's `latest` tag, and the
# release manifest Antigravity CLI's install script reads. Nothing is
# installed or run. A version that cannot be found leaves the file as it was.
#
# Usage: scripts/agent-latest.sh
set -euo pipefail

cd "$(dirname "$0")/.."
OUT=internal/prompt/testdata/latest.json

npm_latest() { npm view "$1" dist-tags.latest; }

agy_latest() {
  local base
  base="$(curl -fsSL https://antigravity.google/cli/install.sh |
    sed -n 's/^DOWNLOAD_BASE_URL="\(https:[^"]*\)".*/\1/p')"
  [[ -n "${base}" ]] || return 1
  curl -fsSL "${base}/manifests/linux_amd64.json" |
    sed -n 's/.*"version"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p'
}

claude="$(npm_latest @anthropic-ai/claude-code)"
codex="$(npm_latest @openai/codex)"
opencode="$(npm_latest @opencode/cli)"
agy="$(agy_latest)"

for version in "${claude}" "${codex}" "${opencode}" "${agy}"; do
  [[ "${version}" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || {
    echo "agent-latest: \"${version}\" is not a release version; ${OUT} is unchanged" >&2
    exit 1
  }
done

cat >"${OUT}" <<JSON
{
  "checked": "$(date -u +%Y-%m-%d)",
  "versions": {
    "claude": "${claude}",
    "codex": "${codex}",
    "opencode": "${opencode}",
    "agy": "${agy}"
  }
}
JSON
cat "${OUT}"
