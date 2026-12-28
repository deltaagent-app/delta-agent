#!/usr/bin/env bash
# Start the delta-agent server in the background.
#
# Usage: scripts/start.sh [--build | --build-go] [--foreground] [--config PATH] [--addr ADDR]
#   --build     full build: SPA -> internal/api/dist, embed, binary (`make build`)
#   --build-go  backend only (`make build-go`); the embedded UI is left as it is
# See scripts/server.sh for details.
set -euo pipefail
exec "$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)/server.sh" start "$@"
