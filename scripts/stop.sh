#!/usr/bin/env bash
# Stop the delta-agent server gracefully, with SIGKILL as a fallback.
#
# Usage: scripts/stop.sh [--timeout SECONDS]
#   --timeout  seconds to wait for the server to drain before SIGKILL
#              (default 180: the server's 2m30s shutdown grace, plus a
#              margin; 0 kills at once)
# See scripts/server.sh for details.
set -euo pipefail
exec "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/server.sh" stop "$@"
