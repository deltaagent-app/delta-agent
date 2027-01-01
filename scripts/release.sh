#!/bin/sh
# Builds and publishes Delta Agent's release files. The release workflow of the
# public GitHub repository (.github/workflows/release.yml) runs `build`,
# `publish` and `tap` for every version tag; docs/development.md, "Releasing
# Delta Agent", has the whole procedure.
#
#   scripts/release.sh build [vX.Y.Z]    build the release files into release/
#   scripts/release.sh notes vX.Y.Z      print that version's CHANGELOG.md section
#   scripts/release.sh changelog [vX.Y.Z]
#                                        print the entries in changelog.d/; with
#                                        a version, write them into CHANGELOG.md
#                                        as its section and delete their files
#   scripts/release.sh changes           what an upgrade note must cover: the
#                                        migrations, config and API changes since
#                                        the last release tag
#   scripts/release.sh publish           (the workflow, on a tag) sign SHA256SUMS
#                                        and create the GitHub release
#   scripts/release.sh tap               (the workflow, on a tag) commit the
#                                        formula to the Homebrew tap
#
# build makes, in release/:
#   delta-agent_<version>_<os>_<arch>.tar.gz  linux and darwin, amd64 and arm64:
#                                          the static binary, README, CHANGELOG,
#                                          THIRD-PARTY-NOTICES.txt
#   install.sh                             the installer, its location filled in
#   delta-agent.rb                            the Homebrew formula
#   SHA256SUMS                             the sums of all of the above
#   latest.json                            the release-check manifest, for the
#                                          highest stable release only
#   RELEASE_NOTES.md                       the release's description
#
# With a version tag (the argument, or the workflow's tag) the tag must be the
# commit checked out, the tree clean, CHANGELOG.md must have a section for it
# and changelog.d/ no entry left. Without one it is a try-out build named by scripts/version.sh.
#
# Environment:
#   TARGETS       default "linux/amd64 linux/arm64 darwin/amd64 darwin/arm64"
#   RELEASE_DIR   default release
#   SKIP_WEB      1 uses web/dist as built instead of running npm ci and
#                 npm run build
#   RELEASE_URL   the GitHub repository the release is published in, such as
#                 https://github.com/<owner>/delta-agent; default the one whose
#                 workflow runs. Without one install.sh needs --from,
#                 delta-agent.rb names no URL and the binary no release check.
#   GH_TOKEN      publish: a token that may write the repository's releases
#   HOMEBREW_TAP_REPO, HOMEBREW_TAP_TOKEN
#                 tap: the tap's GitHub repository (<owner>/homebrew-delta-agent)
#                 and a token that may push to it; the formula is committed
#                 there for the highest release. Unset skips the tap.
set -eu

cd "$(dirname "$0")/.."

PACKAGE=delta-agent
# Who commits to the tap: the project's neutral identity.
TAP_NAME="Delta Agent maintainers"
TAP_EMAIL="maintainers@delta-agent.invalid"
TARGETS="${TARGETS:-linux/amd64 linux/arm64 darwin/amd64 darwin/arm64}"
RELEASE_DIR="${RELEASE_DIR:-release}"
SKIP_WEB="${SKIP_WEB:-0}"
if [ -z "${RELEASE_URL:-}" ] && [ -n "${GITHUB_REPOSITORY:-}" ]; then
	RELEASE_URL="${GITHUB_SERVER_URL:-https://github.com}/$GITHUB_REPOSITORY"
fi
RELEASE_URL="${RELEASE_URL:-}"
# Who signs: the keyless certificate of a GitHub Actions job names the workflow
# file and the ref it ran for, .../release.yml@refs/tags/v1.4.2.
SIGNER=""
OIDC_ISSUER=""
if [ -n "$RELEASE_URL" ]; then
	SIGNER="$RELEASE_URL/.github/workflows/release.yml@refs/tags/"
	OIDC_ISSUER="https://token.actions.githubusercontent.com"
fi
# The tag the workflow runs for.
WORKFLOW_TAG=""
[ "${GITHUB_REF_TYPE:-}" != tag ] || WORKFLOW_TAG="${GITHUB_REF_NAME:-}"

die() {
	echo "release: $*" >&2
	exit 1
}
say() { echo "release: $*"; }

is_tag() { printf '%s\n' "$1" | grep -Eq '^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$'; }

# release_versions prints the release tags (vX.Y.Z, no pre-release) as
# X.Y.Z, highest last.
release_versions() {
	git tag -l 'v*' | sed -n 's/^v\([0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*\)$/\1/p' |
		sort -t. -k1,1n -k2,2n -k3,3n
}

# is_highest VERSION: a stable release above every other one. Only that one
# becomes GitHub's latest release, writes latest.json and moves the tap: a
# pre-release or a fix to an older line never does.
is_highest() {
	case "$1" in *-*) return 1 ;; esac
	[ "$(release_versions | tail -n 1)" = "$1" ]
}

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$@"
	else
		shasum -a 256 "$@"
	fi
}

# changelog_section VERSION prints the body of CHANGELOG.md's "## VERSION"
# (or "## [VERSION] - date") section, without its heading.
changelog_section() {
	awk -v want="$1" '
		/^## / {
			if (inside) exit
			h = substr($0, 4); gsub(/[][]/, "", h); split(h, f, /[ \t]/)
			if (f[1] == want) { inside = 1; next }
		}
		inside { print }
	' CHANGELOG.md | sed -e :a -e '/^\n*$/{$d;N;ba' -e '}' | sed '/./,$!d'
}

# download_url VERSION FILE
download_url() { printf '%s/releases/download/v%s/%s\n' "${RELEASE_URL:-@RELEASE_URL@}" "$1" "$2"; }

cmd_notes() {
	ref="${1:-}"
	is_tag "$ref" || die "notes needs a version tag (v1.4.2)"
	body="$(changelog_section "${ref#v}")"
	[ -n "$body" ] || die "CHANGELOG.md has no section \"## ${ref#v}\""
	printf '%s\n' "$body"
}

# changelog_files lists the entries in changelog.d/, one path per line.
changelog_files() {
	for f in changelog.d/*.md; do
		[ -e "$f" ] && [ "$f" != changelog.d/README.md ] || continue
		printf '%s\n' "$f"
	done
}

# changelog_entries prints the entries of changelog.d/ as one section's body:
# grouped under each heading, in the order of the file names. It fails on a file
# that would not fold cleanly.
changelog_entries() {
	set --
	while IFS= read -r f; do
		[ -n "$f" ] || continue
		[ -s "$f" ] || die "$f is empty"
		set -- "$@" "$f"
	done <<EOF
$(changelog_files)
EOF
	[ $# -gt 0 ] || return 0
	awk '
		function bad(file, why) {
			print "release: " file ": " why | "cat >&2"
			failed = 1
		}
		function close_group() {
			if (last != "" && !filled) bad(last, (group == "" ? "no \"### \" heading" : "\"### " group "\" has no entry"))
		}
		BEGIN {
			n = split("Added|Changed|Removed|Fixed|Security|Upgrade notes", order, "|")
			for (i = 1; i <= n; i++) known[order[i]] = 1
		}
		FNR == 1 { close_group(); last = FILENAME; group = ""; filled = 0; gap = 0 }
		{ sub(/[ \t\r]+$/, "") }
		/^#/ {
			if (group != "") close_group()
			group = substr($0, 5); filled = 0; gap = 0
			if ($0 !~ /^### / || !(group in known)) {
				bad(FILENAME, "\"" $0 "\" is not one of ### Added, Changed, Removed, Fixed, Security, Upgrade notes")
				filled = 1
			}
			next
		}
		$0 == "" { gap = 1; next }
		group == "" { if (!filled) bad(FILENAME, "text before the first \"### \" heading"); filled = 1; next }
		!filled && !/^- / { bad(FILENAME, "an entry under \"### " group "\" starts with \"- \"") }
		{
			# A blank line stays inside an entry, not between two.
			if (gap && filled && !/^- /) body[group] = body[group] "\n"
			body[group] = body[group] $0 "\n"
			filled = 1; gap = 0
		}
		END {
			close_group()
			if (failed) exit 1
			for (i = 1; i <= n; i++) {
				if (body[order[i]] == "") continue
				printf "%s### %s\n\n%s", sep, order[i], body[order[i]]
				sep = "\n"
			}
		}
	' "$@"
}

cmd_changelog() {
	ref="${1:-}"
	if grep -Eiq '^## \[?Unreleased' CHANGELOG.md; then
		die "CHANGELOG.md has an Unreleased section: move its entries to files in changelog.d/ (changelog.d/README.md)"
	fi
	entries="$(changelog_entries)" || exit 1
	if [ -z "$ref" ]; then
		[ -z "$entries" ] || printf '%s\n' "$entries"
		return 0
	fi
	is_tag "$ref" || die "changelog needs a version tag (v1.4.2)"
	version="${ref#v}"
	[ -n "$entries" ] || die "changelog.d/ has no entries"
	[ -z "$(changelog_section "$version")" ] ||
		die "CHANGELOG.md already has a section \"## $version\": add the output of scripts/release.sh changelog to it by hand, then delete the files"
	new="$(mktemp)"
	SECTION="## $version - $(date -u +%Y-%m-%d)

$entries" awk '
		!done && /^## / { print ENVIRON["SECTION"] "\n"; done = 1 }
		{ print }
		END { if (!done) print "\n" ENVIRON["SECTION"] }
	' CHANGELOG.md >"$new"
	cat "$new" >CHANGELOG.md
	rm -f "$new"
	changelog_files | while IFS= read -r f; do rm -f "$f"; done
	say "wrote \"## $version\" in CHANGELOG.md and deleted its files in changelog.d/"
	say "now check its upgrade notes against scripts/release.sh changes"
}

cmd_changes() {
	if is_tag "${1:-}"; then
		head_ref="$1"
	else
		head_ref=HEAD
	fi
	prev="$(git describe --tags --abbrev=0 --match 'v[0-9]*.[0-9]*.[0-9]*' "$head_ref^" 2>/dev/null || true)"
	latest="$(ls internal/store/migrations | sed -n 's/^\([0-9][0-9]*\)_.*\.sql$/\1/p' | tail -n 1)"
	if [ -z "$prev" ]; then
		echo "No release before $head_ref: this is the first."
		echo "Database: every migration up to $latest."
		return 0
	fi
	echo "Since $prev ($(git rev-list --count "$prev..$head_ref") commits):"
	echo
	echo "Migrations added (schema $(git ls-tree --name-only "$prev" internal/store/migrations/ | sed -n 's|.*/\([0-9][0-9]*\)_.*\.sql$|\1|p' | tail -n 1) -> $latest):"
	git diff --name-only --diff-filter=A "$prev" "$head_ref" -- internal/store/migrations/ | sed 's/^/  /'
	echo
	echo "Config (internal/config):"
	git diff --stat "$prev" "$head_ref" -- internal/config/ ':!*_test.go' | sed 's/^/  /'
	echo
	echo "HTTP API contract (docs/contracts/api.md, internal/api/openapi.json):"
	git diff --stat "$prev" "$head_ref" -- docs/contracts/api.md internal/api/openapi.json | sed 's/^/  /'
	echo
	echo "Merged:"
	# The merge queue squashes a pull request into one ordinary commit.
	git log --first-parent --format='  %s' "$prev..$head_ref"
}

# fill replaces the @…@ placeholders of install.sh.
fill() {
	sed -e "s|@RELEASES_URL@|${RELEASE_URL:+$RELEASE_URL/releases}|" -e "s|@SIGNER@|$SIGNER|" -e "s|@OIDC_ISSUER@|$OIDC_ISSUER|" "$1"
}

write_formula() {
	# formula_target OS ARCH prints the url and sha256 lines of one target.
	formula_target() {
		f="${PACKAGE}_${version}_$1_$2.tar.gz"
		[ -f "$RELEASE_DIR/$f" ] || return 0
		url="$(download_url "$version" "$f")"
		printf '      url "%s"\n      sha256 "%s"\n' "$url" "$(sha256 "$RELEASE_DIR/$f" | awk '{print $1}')"
	}
	cat >"$RELEASE_DIR/delta-agent.rb" <<EOF
# Delta Agent $version, written by scripts/release.sh. Do not edit: the release
# workflow replaces it.
class DeltaAgent < Formula
  desc "Local control plane for coding agents"
  homepage "${RELEASE_URL:-@RELEASE_URL@}"
  version "$version"
  license "EUPL-1.2"

  on_macos do
    on_arm do
$(formula_target darwin arm64)
    end
    on_intel do
$(formula_target darwin amd64)
    end
  end

  on_linux do
    on_arm do
$(formula_target linux arm64)
    end
    on_intel do
$(formula_target linux amd64)
    end
  end

  def install
    bin.install "delta-agent"
  end

  def caveats
    <<~EOS
      Delta Agent drives an agent CLI (claude, codex, opencode or agy) that you
      install and sign in to yourself, and needs git 2.39 or later. The
      built-in terminal host runs on macOS and Linux. Herdr is optional.

        delta-agent doctor   checks all of this and names any fix
        delta-agent          starts the server on http://127.0.0.1:8789

      After an upgrade, restart a running server: it keeps the version it
      started with.
    EOS
  end

  test do
    assert_equal version.to_s, shell_output("#{bin}/delta-agent version").strip
  end
end
EOF
}

write_notes() {
	notes="$RELEASE_DIR/RELEASE_NOTES.md"
	if [ -n "$tag" ]; then
		case "$version" in *-*)
			printf '%s\n\n' "**A pre-release.** install.sh and Homebrew go on installing the newest release unless this version is asked for by name." >"$notes"
			;;
		*) : >"$notes" ;;
		esac
		# A release page does not resolve the changelog's links to files here.
		links='\1'
		[ -z "$RELEASE_URL" ] || links="$RELEASE_URL/blob/$tag/\\1"
		changelog_section "$version" |
			sed -E "s#\]\((docs/|LICENSE\)|README\.md|CHANGELOG\.md)#]($links#g" >>"$notes"
	else
		echo "A try-out build of $(git rev-parse --short HEAD), not a release." >"$notes"
	fi
	[ -n "$RELEASE_URL" ] && [ -n "$tag" ] || return 0
	{
		echo
		echo "## Install"
		echo
		echo '```sh'
		echo "curl -fsSL $(download_url "$version" install.sh) | sh -s -- --version $version"
		echo '```'
		echo
		echo "It installs \`delta-agent\` into \`~/.local/bin\` (\`--dir\` picks another folder) for Linux or"
		echo "macOS, amd64 or arm64, after checking it against \`SHA256SUMS\`, and against that file's"
		echo "signature when [cosign](https://docs.sigstore.dev/cosign/system_config/installation/) is installed."
		if [ -n "${HOMEBREW_TAP_REPO:-}" ] && is_highest "$version"; then
			echo
			echo "With Homebrew:"
			echo
			echo '```sh'
			echo "brew install ${HOMEBREW_TAP_REPO%%/*}/delta-agent/delta-agent"
			echo '```'
		fi
		echo
		echo "To check a download by hand:"
		echo
		echo '```sh'
		echo "cosign verify-blob --bundle SHA256SUMS.sigstore.json \\"
		echo "  --certificate-identity '$SIGNER$tag' \\"
		echo "  --certificate-oidc-issuer '$OIDC_ISSUER' SHA256SUMS"
		echo "sha256sum --check --ignore-missing SHA256SUMS"
		echo '```'
	} >>"$notes"
}

json_escape() { printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g'; }

# write_manifest writes release/latest.json for the highest stable release only.
# It is not part of SHA256SUMS. publish attaches it to that release, which
# GitHub serves as releases/latest.
write_manifest() {
	[ -n "$tag" ] && [ -n "$RELEASE_URL" ] || return 0
	is_highest "$version" || return 0
	released_at="$(git log -1 --format=%cI 2>/dev/null || true)"
	[ -n "$released_at" ] || released_at="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
	printf '{\n  "version": "%s",\n  "released_at": "%s",\n  "release_url": "%s",\n  "install_url": "%s"\n}\n' \
		"$(json_escape "$version")" "$(json_escape "$released_at")" \
		"$(json_escape "$RELEASE_URL/releases/tag/$tag")" "$(json_escape "$(download_url "$version" install.sh)")" \
		>"$RELEASE_DIR/latest.json"
}

cmd_build() {
	ref="${1:-$WORKFLOW_TAG}"
	tag=""
	if [ -n "$ref" ]; then
		is_tag "$ref" || die "\"$ref\" is not a version tag (v1.4.2, v1.5.0-rc.1)"
		tagged="$(git rev-parse -q --verify "refs/tags/$ref^{commit}")" ||
			die "no git tag $ref here (git fetch --tags?)"
		[ "$tagged" = "$(git rev-parse HEAD)" ] ||
			die "$ref is not the commit checked out; check it out first"
		# Untracked files count: Go stamps the binary vcs.modified=true for them.
		[ -z "$(git status --porcelain)" ] ||
			die "the tree has changes or untracked files, which would go into ${ref#v}; commit, ignore or remove them"
		tag="$ref"
		version="${ref#v}"
		[ -n "$(changelog_section "$version")" ] ||
			die "CHANGELOG.md has no section \"## $version\": write its notes and upgrade notes first"
		[ -z "$(changelog_files)" ] ||
			die "changelog.d/ still has entries that $version would leave out: run scripts/release.sh changelog $ref first"
	else
		version="$(scripts/version.sh)"
	fi

	for target in $TARGETS; do
		case "$target" in
		linux/amd64 | linux/arm64 | darwin/amd64 | darwin/arm64) ;;
		windows/*) die "no native Windows build: Windows runs the linux binary inside WSL 2" ;;
		*) die "unknown target $target (linux/amd64, linux/arm64, darwin/amd64, darwin/arm64)" ;;
		esac
	done

	if [ -n "$tag" ]; then
		say "Delta Agent $version ($tag)"
	else
		say "Delta Agent $version (a try-out build, not a release)"
	fi
	rm -rf "$RELEASE_DIR"
	mkdir -p "$RELEASE_DIR/.stage"

	# The UI, once for every target.
	if [ "$SKIP_WEB" = 1 ]; then
		[ -f web/dist/index.html ] || die "SKIP_WEB=1 but web/dist has no build (cd web && npm ci && npm run build)"
	else
		(cd web && npm ci --no-audit --no-fund && npm run build)
	fi
	mkdir -p internal/api/dist
	find internal/api/dist -mindepth 1 -maxdepth 1 ! -name .gitkeep -exec rm -rf {} +
	cp -r web/dist/. internal/api/dist/

	# The archives carry the commit's time and no owner, so a rebuild of the
	# same commit gives the same bytes.
	epoch="$(git log -1 --format=%ct)"
	gnu_tar=0
	tar --version 2>/dev/null | grep -q 'GNU tar' && gnu_tar=1
	[ "$gnu_tar" = 1 ] || say "not GNU tar: the archives will carry this build's times and owner"

	for target in $TARGETS; do
		os="${target%/*}"
		arch="${target#*/}"
		name="${PACKAGE}_${version}_${os}_${arch}"
		say "building $name"
		stage="$RELEASE_DIR/.stage/$name"
		mkdir -p "$stage"
		GOOS="$os" GOARCH="$arch" scripts/notices.sh
		cp internal/api/dist/THIRD-PARTY-NOTICES.txt "$stage/"
		ldflags="-s -w -X main.version=$version"
		if [ -n "$RELEASE_URL" ]; then
			ldflags="$ldflags -X deltaagent.app/delta-agent/internal/updates.defaultReleasesURL=$RELEASE_URL/releases"
		fi
		# Only an official release knows the public tracker (Report a problem):
		# not a try-out build, nor a fork's release.
		if [ -n "$tag" ] && [ "${GITHUB_REPOSITORY:-deltaagent-app/delta-agent}" = deltaagent-app/delta-agent ]; then
			ldflags="$ldflags -X deltaagent.app/delta-agent/internal/config.defaultIssueURL=https://github.com/deltaagent-app/delta-agent/issues"
		fi
		CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath \
			-ldflags="$ldflags" -o "$stage/$PACKAGE" ./cmd/delta-agent
		cp README.md CHANGELOG.md LICENSE "$stage/"
		chmod 0755 "$stage/$PACKAGE"
		chmod 0644 "$stage"/*.md
		if [ "$gnu_tar" = 1 ]; then
			tar --sort=name --mtime="@$epoch" --owner=0 --group=0 --numeric-owner \
				-cf - -C "$RELEASE_DIR/.stage" "$name" | gzip -n -9 >"$RELEASE_DIR/$name.tar.gz"
		else
			tar -cf - -C "$RELEASE_DIR/.stage" "$name" | gzip -n -9 >"$RELEASE_DIR/$name.tar.gz"
		fi
	done

	rm -rf "$RELEASE_DIR/.stage"

	fill scripts/install.sh >"$RELEASE_DIR/install.sh"
	chmod 0755 "$RELEASE_DIR/install.sh"
	write_formula
	(cd "$RELEASE_DIR" && sha256 *.tar.gz install.sh delta-agent.rb >SHA256SUMS)
	write_notes
	write_manifest

	[ -n "$RELEASE_URL" ] ||
		say "no RELEASE_URL: install.sh needs --from $RELEASE_DIR, and delta-agent.rb names no download URL"
	say "done:"
	(cd "$RELEASE_DIR" && ls -l)
}

# need_built_tag sets tag and version from the workflow's tag, and checks that
# RELEASE_DIR holds that version as it was built.
need_built_tag() {
	tag="$WORKFLOW_TAG"
	is_tag "$tag" || die "$1 runs in the release workflow of a version tag (GITHUB_REF_TYPE, GITHUB_REF_NAME)"
	version="${tag#v}"
	[ -f "$RELEASE_DIR/SHA256SUMS" ] || die "no $RELEASE_DIR/SHA256SUMS: run build first"
	(cd "$RELEASE_DIR" && sha256sum -c SHA256SUMS) || die "the files do not match SHA256SUMS"
	grep -q "_${version}_" "$RELEASE_DIR/SHA256SUMS" || die "$RELEASE_DIR holds no build of $version"
}

cmd_publish() {
	need_built_tag publish
	[ -n "${GH_TOKEN:-}" ] && [ -n "$RELEASE_URL" ] || die "publish needs GH_TOKEN and RELEASE_URL (the workflow gives both)"
	command -v gh >/dev/null 2>&1 || die "no gh, GitHub's CLI"
	command -v cosign >/dev/null 2>&1 || die "no cosign"

	scripts/verify-publication.sh package "$RELEASE_URL" "$tag"
	# Only the first stable tag with the new CLI starts the clock. Use
	# publication day, not the commit or a pre-release build date.
	case "$version" in
	*-*) ;;
	*)
		first=$(git tag --sort=creatordate | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' |
			while read -r candidate; do
				if git cat-file -e "$candidate:cmd/delta-agent/main.go" 2>/dev/null; then
					echo "$candidate"
					break
				fi
			done)
		if [ "$first" = "$tag" ]; then
			today=$(date -u +%Y-%m-%d)
			floor=$(echo "$today" | awk -F- '{if ($2=="02" && $3=="29") print $1+1 "-03-01"; else print $1+1 "-" $2 "-" $3}')
			printf '\nR is %s (%s UTC). Transition aliases cannot be removed before %s, or until a later major after two subsequent minor releases and one minor release of notice.\n' "$tag" "$today" "$floor" >>"$RELEASE_DIR/RELEASE_NOTES.md"
		fi
		;;
	esac
	say "signing SHA256SUMS as $SIGNER$tag"
	cosign sign-blob --yes --bundle "$RELEASE_DIR/SHA256SUMS.sigstore.json" "$RELEASE_DIR/SHA256SUMS" >/dev/null
	# Checked here with the identity install.sh and the notes check, so a
	# release whose signature they would refuse is never published.
	cosign verify-blob --bundle "$RELEASE_DIR/SHA256SUMS.sigstore.json" \
		--certificate-identity "$SIGNER$tag" --certificate-oidc-issuer "$OIDC_ISSUER" \
		"$RELEASE_DIR/SHA256SUMS" || die "the new signature does not verify as $SIGNER$tag"

	set --
	for f in $(awk '{print $2}' "$RELEASE_DIR/SHA256SUMS") SHA256SUMS SHA256SUMS.sigstore.json; do
		set -- "$@" "$RELEASE_DIR/$f"
	done
	latest=false
	prerelease=false
	case "$version" in *-*) prerelease=true ;; esac
	if is_highest "$version"; then
		latest=true
		[ -f "$RELEASE_DIR/latest.json" ] || write_manifest
		set -- "$@" "$RELEASE_DIR/latest.json"
	fi

	# A draft until every file is attached: nobody sees half a release, and
	# releases/latest moves only once its latest.json is there. A draft left by
	# a failed run is replaced; verify-publication.sh refused a published one.
	export GH_REPO="${RELEASE_URL#*://}"
	if [ "$(gh release view "$tag" --json isDraft --jq .isDraft 2>/dev/null || true)" = true ]; then
		say "replacing the draft an earlier run left"
		gh release delete "$tag" --yes
	fi
	gh release create "$tag" --draft --verify-tag --prerelease="$prerelease" \
		--title "Delta Agent $version" --notes-file "$RELEASE_DIR/RELEASE_NOTES.md" "$@"
	gh release edit "$tag" --draft=false --prerelease="$prerelease" --latest="$latest"
	if [ "$latest" = true ]; then
		say "published $tag as the latest release"
	else
		say "published $tag; the latest release and its latest.json stay as they are"
	fi
}

# cmd_tap commits the formula to the Homebrew tap, for the highest release
# only. It is apart from publish so that it can be run again, and so that the
# tap's token and the release's never meet in one job.
cmd_tap() {
	need_built_tag tap
	if [ -z "${HOMEBREW_TAP_REPO:-}" ]; then
		say "no HOMEBREW_TAP_REPO: the tap is not updated"
		return 0
	fi
	if ! is_highest "$version"; then
		say "$version is not the highest stable release: the tap keeps its formula"
		return 0
	fi
	[ -n "${HOMEBREW_TAP_TOKEN:-}" ] || die "HOMEBREW_TAP_REPO is set but HOMEBREW_TAP_TOKEN is not"
	tap="$(mktemp -d)"
	# The helper reads the token from the environment when git asks: it is
	# never in a command line or a remote URL.
	helper='!f() { echo username=x-access-token; echo "password=$HOMEBREW_TAP_TOKEN"; }; f'
	git -c credential.helper="$helper" clone --quiet --depth 1 "https://github.com/$HOMEBREW_TAP_REPO.git" "$tap"
	mkdir -p "$tap/Formula"
	cp "$RELEASE_DIR/delta-agent.rb" "$tap/Formula/delta-agent.rb"
	git -C "$tap" add Formula/delta-agent.rb
	if git -C "$tap" diff --cached --quiet; then
		say "the tap already has $version"
	else
		GIT_AUTHOR_NAME="$TAP_NAME" GIT_AUTHOR_EMAIL="$TAP_EMAIL" \
			GIT_COMMITTER_NAME="$TAP_NAME" GIT_COMMITTER_EMAIL="$TAP_EMAIL" \
			git -C "$tap" commit --quiet -m "delta-agent $version"
		git -C "$tap" -c credential.helper="$helper" push --quiet origin HEAD
		say "the tap now installs $version"
	fi
	rm -rf "$tap"
}

case "${1:-}" in
build) shift; cmd_build "$@" ;;
notes) shift; cmd_notes "$@" ;;
changelog) shift; cmd_changelog "$@" ;;
changes) shift; cmd_changes "$@" ;;
publish) cmd_publish ;;
tap) cmd_tap ;;
*) die "usage: scripts/release.sh build [vX.Y.Z] | notes vX.Y.Z | changelog [vX.Y.Z] | changes | publish | tap" ;;
esac
