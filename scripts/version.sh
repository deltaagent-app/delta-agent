#!/bin/sh
# Prints the version a build of Delta Agent reports (`delta-agent version`,
# /api/health, a runner's hello): a semantic version without the leading v,
# made from the nearest version tag (vX.Y.Z or vX.Y.Z-pre) of the checkout.
#
#   v1.4.2 checked out                     1.4.2
#   v1.4.2 checked out, with changes       1.4.2+dirty
#   3 commits after v1.4.2                 1.4.3-dev.3+g1a2b3c4
#   3 commits after v1.5.0-rc.1            1.5.0-rc.1.dev.3+g1a2b3c4
#   no version tag yet                     0.0.0-dev+g1a2b3c4
#   not a git checkout                     0.0.0-dev
#
# A build between two releases sorts above the one before it and below the
# next, as Go's pseudo-versions do; ".dirty" or "+dirty" marks changes not
# committed. `make build` and scripts/publish-image.sh use it; a release
# build takes its version from the tag itself (scripts/release.sh).
set -eu

cd "$(dirname "$0")/.."

if ! git rev-parse --verify -q HEAD >/dev/null 2>&1; then
	echo 0.0.0-dev
	exit 0
fi

dirty=""
git diff --quiet HEAD -- 2>/dev/null || dirty=dirty

# --long always prints <tag>-<commits>-g<hash>, even on the tag itself.
desc="$(git describe --tags --long --match 'v[0-9]*.[0-9]*.[0-9]*' 2>/dev/null || true)"
tag="${desc%-*-g*}"
if [ -z "$desc" ] || ! printf '%s\n' "$tag" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'; then
	echo "0.0.0-dev+g$(git rev-parse --short HEAD)${dirty:+.$dirty}"
	exit 0
fi

rest="${desc#"$tag"-}" # <commits>-g<hash>
commits="${rest%%-*}"
hash="${rest#*-}"
base="${tag#v}"

if [ "$commits" = 0 ]; then
	echo "$base${dirty:++$dirty}"
	exit 0
fi

case "$base" in
*-*) # after a pre-release: still below the release it leads to
	echo "$base.dev.$commits+$hash${dirty:+.$dirty}"
	;;
*) # after a release: a pre-release of the next patch
	major="${base%%.*}"
	minor="${base#*.}"
	minor="${minor%%.*}"
	patch="${base##*.}"
	echo "$major.$minor.$((patch + 1))-dev.$commits+$hash${dirty:+.$dirty}"
	;;
esac
