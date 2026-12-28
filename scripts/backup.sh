#!/usr/bin/env sh
# Write a consistent delta-agent database copy.
#
# Usage:
#   scripts/backup.sh [--config PATH] [--out PATH]
#
# The default output is <data dir>/backups/delta-agent-<timestamp>.db.zst, matching
# `delta-agent backup` and POST /api/admin/backup: a zstd-compressed VACUUM INTO
# copy without the search index. Safe to run while the server is live: the
# copy reads a consistent snapshot.
set -eu

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
bin="$root/bin/delta-agent"

if [ ! -x "$bin" ]; then
	echo "backup: $bin not found; run \`make build\` first" >&2
	exit 1
fi

exec "$bin" backup "$@"
