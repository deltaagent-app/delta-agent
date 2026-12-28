#!/bin/sh
# Builds Delta Agent's container image for linux/amd64 and linux/arm64 and
# pushes it. The public repository's release workflow
# (.github/workflows/release.yml) runs it for every version tag, and the
# private project's pipeline (.gitlab-ci.yml) for a branch, by hand. It also
# runs wherever Docker has the buildx plugin, after a `docker login` to the
# registry. docs/development.md, "Releasing the
# container image", has the whole procedure.
#
#   scripts/publish-image.sh v1.4.2       tags 1.4.2, 1.4 and latest
#   scripts/publish-image.sh v1.5.0-rc.1  tag 1.5.0-rc.1 only
#   scripts/publish-image.sh              the branch: tag main, for instance
#
# A version is a git tag on the commit checked out, in a clean tree. 1.4
# and latest move only when it is the highest release of its line and of
# all, so a fix to an older line never takes latest back.
#
# Environment:
#   IMAGE      the repository; default $CI_REGISTRY_IMAGE/delta-agent in a
#              GitLab pipeline, else ghcr.io/<owner>/delta-agent. Pushing a
#              branch by hand needs it named: the public image holds releases.
#   PLATFORMS  default linux/amd64,linux/arm64
#   PUSH       1 (default) pushes; 0 builds every platform and keeps nothing
#   DRY_RUN    1 prints the tags and the build command, and builds nothing
#   BINFMT     1 installs QEMU emulators for the platforms the daemon cannot
#              run (a privileged container;
#              they last until the machine restarts)
#   BUILDER    the buildx builder; default delta-agent-publish, created when
#              missing
set -eu

cd "$(dirname "$0")/.."

image_named="${IMAGE:-${CI_REGISTRY_IMAGE:-}}"
if [ -z "${IMAGE:-}" ] && [ -n "${CI_REGISTRY_IMAGE:-}" ]; then
	IMAGE="$CI_REGISTRY_IMAGE/delta-agent"
fi
# Registry names are lower case, a GitHub owner's need not be.
IMAGE="${IMAGE:-ghcr.io/$(printf '%s' "${GITHUB_REPOSITORY:-deltaagent-app/delta-agent}" | tr 'A-Z' 'a-z')}"
PLATFORMS="${PLATFORMS:-linux/amd64,linux/arm64}"
PUSH="${PUSH:-1}"
DRY_RUN="${DRY_RUN:-0}"
BINFMT="${BINFMT:-0}"
BUILDER="${BUILDER:-delta-agent-publish}"
BINFMT_IMAGE="${BINFMT_IMAGE:-docker.io/tonistiigi/binfmt:qemu-v10.2.3@sha256:400a4873b838d1b89194d982c45e5fb3cda4593fbfd7e08a02e76b03b21166f0}"

die() {
	echo "publish-image: $*" >&2
	exit 1
}

# release_versions prints the release tags (vX.Y.Z, no pre-release) as
# X.Y.Z, highest last.
release_versions() {
	git tag -l 'v*' | sed -n 's/^v\([0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*\)$/\1/p' |
		sort -t. -k1,1n -k2,2n -k3,3n
}

ref="${1:-${CI_COMMIT_TAG:-}}"
if [ -z "$ref" ] && [ "${GITHUB_REF_TYPE:-}" = tag ]; then
	ref="$GITHUB_REF_NAME"
fi
if [ -n "$ref" ]; then
	version="${ref#v}"
	if ! printf '%s\n' "$ref" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'; then
		die "\"$ref\" is not a version tag (v1.4.2, v1.5.0-rc.1)"
	fi
	tagged="$(git rev-parse -q --verify "refs/tags/$ref^{commit}")" ||
		die "no git tag $ref here (git fetch --tags?)"
	[ "$tagged" = "$(git rev-parse HEAD)" ] ||
		die "$ref is not the commit checked out; check it out first"
	[ -z "$(git status --porcelain)" ] ||
		die "the tree has changes, which would go into $version; commit or stash them"
	tags="$version"
	case "$version" in
	*-*) ;; # a pre-release: its own tag only
	*)
		line="${version%.*}"
		if [ "$(release_versions | awk -F. -v line="$line" '$1 "." $2 == line' | tail -n 1)" = "$version" ]; then
			tags="$tags $line"
		fi
		if [ "$(release_versions | tail -n 1)" = "$version" ]; then
			tags="$tags latest"
		fi
		;;
	esac
	build_version="$version"
else
	[ "$PUSH" != 1 ] || [ "$DRY_RUN" = 1 ] || [ -n "$image_named" ] ||
		die "name the registry of a branch image with IMAGE; $IMAGE is for releases"
	branch="${CI_COMMIT_REF_NAME:-$(git rev-parse --abbrev-ref HEAD)}"
	[ "$branch" != HEAD ] || die "no branch checked out: give a version tag, or check out a branch"
	# The branch as a tag: CI_COMMIT_REF_SLUG's rules.
	slug="$(printf '%s' "$branch" | tr 'A-Z' 'a-z' | sed 's/[^a-z0-9]/-/g' | cut -c1-63 | sed 's/^-*//; s/-*$//')"
	[ -n "$slug" ] && [ "$slug" != latest ] || die "branch \"$branch\" makes no usable image tag"
	tags="$slug"
	# The semver delta-agent version reports between releases: 1.4.3-dev.3+g1a2b3c4.
	build_version="$(scripts/version.sh)"
fi

# Only an official release knows the public tracker (Report a problem): not a
# branch's image, nor a fork's release.
issue_url=""
if [ -n "$ref" ] && [ "${GITHUB_REPOSITORY:-deltaagent-app/delta-agent}" = deltaagent-app/delta-agent ]; then
	issue_url="https://github.com/deltaagent-app/delta-agent/issues"
fi

set -- --builder "$BUILDER" --platform "$PLATFORMS" \
	--build-arg "VERSION=$build_version" \
	--build-arg "ISSUE_URL=$issue_url" \
	--label "org.opencontainers.image.title=Delta Agent" \
	--label "org.opencontainers.image.licenses=EUPL-1.2" \
	--label "org.opencontainers.image.version=$build_version" \
	--label "org.opencontainers.image.revision=$(git rev-parse HEAD)" \
	--label "org.opencontainers.image.created=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
# ghcr.io links the package to the repository this label names.
source_url="${CI_PROJECT_URL:-}"
if [ -n "${GITHUB_REPOSITORY:-}" ]; then
	source_url="${GITHUB_SERVER_URL:-https://github.com}/$GITHUB_REPOSITORY"
fi
if [ -n "$source_url" ]; then
	set -- "$@" --label "org.opencontainers.image.source=$source_url"
fi
for tag in $tags; do
	set -- "$@" --tag "$IMAGE:$tag"
done
if [ "$PUSH" = 1 ]; then
	set -- "$@" --push
else
	set -- "$@" --output type=cacheonly
fi

echo "publish-image: $IMAGE, version $build_version, for $PLATFORMS"
echo "publish-image: tags $tags$([ "$PUSH" = 1 ] || echo ' (not pushed)')"
if [ "$DRY_RUN" = 1 ]; then
	echo "docker buildx build $* ."
	exit 0
fi

docker buildx version >/dev/null 2>&1 || die "this needs Docker's buildx plugin"

if [ "$PUSH" = 1 ]; then
	scripts/verify-publication.sh image "$IMAGE" "${tags%% *}" "$ref"
fi

# Emulators for the platforms this daemon does not run natively. They are
# registered in the kernel, so they go in before the builder starts.
native="linux/$(docker version --format '{{.Server.Arch}}')"
if [ "$BINFMT" = 1 ]; then
	emulate=""
	for p in $(printf '%s' "$PLATFORMS" | tr ',' ' '); do
		[ "$p" = "$native" ] && continue
		arch="${p#linux/}"
		emulate="${emulate:+$emulate,}${arch%%/*}"
	done
	if [ -n "$emulate" ]; then
		docker run --rm --privileged "$BINFMT_IMAGE" --install "$emulate"
	fi
fi

if ! docker buildx inspect "$BUILDER" >/dev/null 2>&1; then
	# buildx takes no daemon from DOCKER_HOST and its TLS variables (the
	# pipeline's dind), only from a context: make one of them.
	if [ -n "${DOCKER_HOST:-}" ]; then
		docker context inspect "$BUILDER-daemon" >/dev/null 2>&1 ||
			docker context create "$BUILDER-daemon" >/dev/null
		docker buildx create --name "$BUILDER" --driver docker-container "$BUILDER-daemon" >/dev/null
	else
		docker buildx create --name "$BUILDER" --driver docker-container >/dev/null
	fi
fi
can="$(docker buildx inspect --bootstrap "$BUILDER" | sed -n 's/^Platforms: *//p' | tr -d '*' | tr -s ', ' '\n\n')"
for p in $(printf '%s' "$PLATFORMS" | tr ',' ' '); do
	printf '%s\n' "$can" | grep -qx "$p" ||
		die "builder $BUILDER cannot build $p: run with BINFMT=1, or install QEMU's binfmt handlers (docker run --rm --privileged $BINFMT_IMAGE --install ${p#linux/})"
done

docker buildx build "$@" .
