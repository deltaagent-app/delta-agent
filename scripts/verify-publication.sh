#!/bin/sh
# Read-only checks around a publication. Never send registry credentials to
# the vanity domain, or follow a redirect with a token.
#
#   verify-publication.sh package REPOSITORY_URL GIT_TAG
#   verify-publication.sh image IMAGE TAG [GIT_TAG]
#   verify-publication.sh public-image IMAGE TAG     (after the push)
#
# A release (package, or image with its GIT_TAG) needs go-import metadata
# naming the repository it is published from, and that repository must be
# public. A branch image has no GIT_TAG and skips both: it only goes to a
# registry, and the project building it need not be the public one.
#
# The repository of an image is RELEASE_URL, else the one whose workflow or
# pipeline runs, else the origin remote.
set -eu
die() { echo "publication check: $*" >&2; exit 1; }

module=deltaagent.app/delta-agent
grep -Fxq "module $module" go.mod || die "unexpected Go module"

release_repo() {
	repo=${RELEASE_URL:-}
	if [ -z "$repo" ] && [ -n "${GITHUB_REPOSITORY:-}" ]; then
		repo="${GITHUB_SERVER_URL:-https://github.com}/$GITHUB_REPOSITORY"
	fi
	[ -n "$repo" ] || repo=${CI_PROJECT_URL:-$(git remote get-url origin)}
	case "$repo" in
		git@*:* ) repo="https://$(echo "${repo#git@}" | tr : /)" ;;
	esac
	printf '%s\n' "${repo%.git}"
}

# check_release REPOSITORY_URL GIT_TAG
check_release() {
	meta=$(curl -fsSL --proto '=https' --max-time 20 "https://$module?go-get=1") ||
		die "cannot resolve $module"
	printf '%s\n' "$meta" | tr "'" '"' | grep -F 'name="go-import"' |
		grep -F -e "content=\"$module git $1.git\"" -e "content=\"$module git $1\"" >/dev/null ||
		die "go-import does not point to the release repository"
	# Read without credentials, as the installer, Homebrew and Go will.
	GIT_TERMINAL_PROMPT=0 git -c credential.helper= ls-remote --exit-code "$1.git" "refs/tags/$2" >/dev/null 2>&1 ||
		die "$1 is not public, or has no tag $2"
}

case "$1" in
	package)
		check_release "$2" "$3"
		# Only a 404 for the tag's release proves this version is free. A
		# draft is not listed there: release.sh replaces one.
		[ -n "${GH_TOKEN:-}" ] || die "no GH_TOKEN"
		path=${2#*://*/}
		status=$(printf 'Authorization: Bearer %s\n' "$GH_TOKEN" |
			curl -sS --proto '=https' --max-time 20 -o /dev/null -w '%{http_code}' -H @- \
				"${GITHUB_API_URL:-https://api.github.com}/repos/$path/releases/tags/$3") || status=000
		case "$status" in
			404) ;;
			200) die "$3 is already published" ;;
			*) die "cannot read the releases of $path (HTTP $status)" ;;
		esac
		;;
	image)
		case "$2" in */delta-agent) ;; *) die "expected a delta-agent image repository" ;; esac
		[ -z "${4:-}" ] || check_release "$(release_repo)" "$4"
		if result=$(docker buildx imagetools inspect "$2:$3" 2>&1); then
			[ -z "${4:-}" ] || die "image tag already published"
		else
			case "$result" in
				*"manifest unknown"*|*": not found") ;;
				*) die "cannot verify image repository access" ;;
			esac
		fi
		;;
	public-image)
		# Pulls the manifest as someone without an account does.
		host=${2%%/*}
		path=${2#*/}
		token=$(curl -fsS --max-time 20 "https://$host/token?service=$host&scope=repository:$path:pull" 2>/dev/null |
			sed -n 's/.*"token" *: *"\([^"]*\)".*/\1/p')
		[ -n "$token" ] && curl -fsS --max-time 20 -o /dev/null -H "Authorization: Bearer $token" \
			-H 'Accept: application/vnd.oci.image.index.v1+json' "https://$host/v2/$path/manifests/$3" 2>/dev/null ||
			die "$2:$3 cannot be pulled without signing in: make the package public"
		;;
	*) die "expected package, image or public-image" ;;
esac
