#!/bin/sh
# Checks the working tree (tracked files and new ones that are not ignored)
# against the private deny file of scripts/publish-public.sh, so a private
# tracker's ticket id or an employer's name is caught before it reaches main
# and blocks a publish. It prints files and line numbers, never the text.
#
# Without a deny file there is nothing to check and it passes: a clone of
# the public repository has none. A PUBLISH_DENY_FILE that is set must exist.
# The pipeline gets the file from a CI/CD variable of type File with that
# name. publish-public.sh checks more (identities, remotes, symlinks, terminal
# captures) and remains the gate.
set -eu

cd "$(dirname "$0")/.."

deny="${PUBLISH_DENY_FILE:-$(git rev-parse --path-format=absolute --git-common-dir)/info/publish-deny}"
if [ ! -f "$deny" ]; then
	if [ -n "${PUBLISH_DENY_FILE:-}" ]; then
		echo "check-private: PUBLISH_DENY_FILE names no file" >&2
		exit 1
	fi
	echo "check-private: skipped, no deny file"
	exit 0
fi

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
trap 'exit 1' INT TERM

# A file typed into a CI variable can have CRLF line ends.
tr -d '\r' <"$deny" | awk '!/^[[:space:]]*(#|$)/' >"$work/patterns"
if [ ! -s "$work/patterns" ]; then
	echo "check-private: skipped, the deny file has no patterns"
	exit 0
fi

found=0
# result STATUS WHAT: reads a grep's exit status.
result() {
	case $1 in
	0)
		found=1
		echo "check-private: $2 matches a deny pattern:" >&2
		;;
	1) return 1 ;;
	*)
		echo "check-private: matching $2 failed: check the deny file for invalid extended regular expressions" >&2
		exit 1
		;;
	esac
}

git ls-files -co --exclude-standard >"$work/paths"
rc=0
grep -a -n -i -E -f "$work/patterns" "$work/paths" >"$work/hit" || rc=$?
if result "$rc" "a path"; then
	# The path is itself the private text, so only its place is printed.
	sed 's/^\([0-9]*\):.*/  line \1 of git ls-files -co --exclude-standard/' "$work/hit" >&2
fi

rc=0
git grep --untracked --no-textconv --no-color --no-heading --no-break --no-column --full-name \
	-a -n -i -E -f "$work/patterns" -- >"$work/hit" || rc=$?
if result "$rc" "a file"; then
	LC_ALL=C sed -n 's/^\([^:]*:[0-9][0-9]*\):.*$/  \1/p' "$work/hit" >&2
fi

[ "$found" = 0 ] || exit 1
echo "check-private: ok"
