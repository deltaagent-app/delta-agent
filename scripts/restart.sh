#!/usr/bin/env bash
# Restart the delta-agent server: stop, then start.
#
# Usage: scripts/restart.sh [--build | --build-go] [--timeout SECONDS] [--foreground] [--config PATH] [--addr ADDR]
#   --build     full build: SPA -> internal/api/dist, embed, binary (`make build`)
#   --build-go  backend only (`make build-go`); the embedded UI is left as it is
#   --timeout   seconds the stop waits for the server to drain before SIGKILL
#               (default 180)
# See scripts/server.sh for details.
set -euo pipefail
exec "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/server.sh" restart "$@"
