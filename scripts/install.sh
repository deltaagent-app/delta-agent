#!/bin/sh
# Installs Delta Agent: downloads the release binary for this machine, checks
# it against the release's SHA256SUMS (and that file's Sigstore signature
# when cosign is installed), and puts it in ~/.local/bin. When that folder is
# not on PATH, it adds it in your shell's startup file. Running it again
# upgrades in place.
#
#   curl -fsSL <this script's URL> | sh
#   curl -fsSL <this script's URL> | sh -s -- --version 1.4.2 --dir /usr/local/bin
#
# Options, each also an environment variable:
#   --version X.Y.Z  DELTA_AGENT_INSTALL_VERSION  default: the newest release
#                                              (pre-releases only when named)
#   --dir PATH       DELTA_AGENT_INSTALL_DIR      default: ~/.local/bin
#   --from SOURCE    DELTA_AGENT_INSTALL_FROM     a folder or URL that holds one
#                                              release's files: a mirror, or
#                                              the release/ of `make release`
#   --no-modify-path DELTA_AGENT_INSTALL_NO_MODIFY_PATH=1
#                                              leave the shell's startup file alone
#
# Every release attaches this script with its own download location filled
# in (scripts/release.sh). The copy in the repository has none: give it
# --from, or the releases' address in DELTA_AGENT_INSTALL_RELEASES
# (https://github.com/<owner>/delta-agent/releases).
#
# Native Windows is not supported: run it inside WSL 2.
set -eu

# Filled in when a release is built (@…@ means not filled in): the address of
# the GitHub repository's releases, the identity that signs them without the
# tag, and who issues that identity.
RELEASES_URL="${DELTA_AGENT_INSTALL_RELEASES:-@RELEASES_URL@}"
SIGNER="@SIGNER@"
OIDC_ISSUER="@OIDC_ISSUER@"

PACKAGE=delta-agent

say() { printf '%s\n' "$*"; }
warn() { printf 'install: %s\n' "$*" >&2; }
die() {
	printf 'install: %s\n' "$*" >&2
	exit 1
}
filled() { case "$1" in @*@ | "") return 1 ;; *) return 0 ;; esac }

usage() {
	cat <<'USAGE'
Installs Delta Agent for this machine (Linux or macOS, amd64 or arm64).

  --version X.Y.Z  DELTA_AGENT_INSTALL_VERSION  default: the newest release
  --dir PATH       DELTA_AGENT_INSTALL_DIR      default: ~/.local/bin
  --from SOURCE    DELTA_AGENT_INSTALL_FROM     a folder or URL holding one release's files
  --no-modify-path DELTA_AGENT_INSTALL_NO_MODIFY_PATH=1
                                             leave your shell's startup file alone
USAGE
}

detect_platform() {
	case "$(uname -s)" in
	Linux) os=linux ;;
	Darwin) os=darwin ;;
	MINGW* | MSYS* | CYGWIN* | Windows_NT)
		die "native Windows is not supported: open a WSL 2 shell (wsl --install) and run this there"
		;;
	*) die "no Delta Agent build for $(uname -s): releases cover Linux and macOS" ;;
	esac
	case "$(uname -m)" in
	x86_64 | amd64) arch=amd64 ;;
	aarch64 | arm64) arch=arm64 ;;
	*) die "no Delta Agent build for $(uname -m): releases cover amd64 and arm64" ;;
	esac
	# A shell under Rosetta says x86_64 on an Apple silicon Mac.
	if [ "$os" = darwin ] && [ "$arch" = amd64 ] &&
		[ "$(sysctl -n hw.optional.arm64 2>/dev/null || echo 0)" = 1 ]; then
		arch=arm64
	fi
}

# fetch URL-or-path FILE: copies a release file to FILE.
fetch() {
	case "$1" in
	http://* | https://* | file://*)
		if command -v curl >/dev/null 2>&1; then
			curl -fsSL --retry 3 -o "$2" "$1"
		elif command -v wget >/dev/null 2>&1; then
			wget -q -O "$2" "$1"
		else
			die "this needs curl or wget"
		fi
		;;
	*) cp "$1" "$2" ;;
	esac
}

# source_of FILE prints where a file of the chosen release comes from.
source_of() {
	if [ -n "$from" ]; then
		printf '%s/%s\n' "${from%/}" "$1"
	else
		printf '%s/download/v%s/%s\n' "${RELEASES_URL%/}" "$version" "$1"
	fi
}

# newest_release prints the version (X.Y.Z, never a pre-release) latest.json
# names: the manifest attached to the release GitHub serves as the latest,
# which is always the highest stable one.
newest_release() {
	fetch "${RELEASES_URL%/}/latest/download/latest.json" "$tmp/latest.json" ||
		die "could not read the newest release at $RELEASES_URL: is one published yet? A pre-release needs --version"
	sed -n 's/^.*"version" *: *"\([0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*\)".*$/\1/p' "$tmp/latest.json" | head -n 1
}

sha256() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1" | awk '{print $1}'
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$1" | awk '{print $1}'
	else
		die "this needs sha256sum or shasum to check the download"
	fi
}

# verify_signature checks SHA256SUMS against its Sigstore bundle when cosign
# is installed: it was signed by the release workflow of this version's tag.
verify_signature() {
	if ! command -v cosign >/dev/null 2>&1; then
		say "Checked the SHA-256 sums. Install cosign to also check their signature."
		return 0
	fi
	if ! fetch "$(source_of SHA256SUMS.sigstore.json)" "$tmp/SHA256SUMS.sigstore.json" 2>/dev/null; then
		# Every published release is signed. Only a folder may hold a
		# try-out build, which is not.
		[ -n "$from" ] || die "could not download the signature of SHA256SUMS: not installing"
		warn "this release has no SHA256SUMS.sigstore.json; only the SHA-256 sums were checked"
		return 0
	fi
	filled "$SIGNER" && filled "$OIDC_ISSUER" ||
		die "this copy of install.sh does not know who signs releases; use the one attached to a release"
	cosign verify-blob --bundle "$tmp/SHA256SUMS.sigstore.json" \
		--certificate-identity "${SIGNER}v$version" \
		--certificate-oidc-issuer "$OIDC_ISSUER" \
		"$tmp/SHA256SUMS" >/dev/null 2>&1 ||
		die "the signature of SHA256SUMS does not check out: not installing"
	say "Checked the SHA-256 sums and their signature (${SIGNER}v$version)."
}

# startup_file prints the file the person's shell reads in every new terminal,
# or nothing for a shell this script does not know.
startup_file() {
	case "${SHELL:-}" in
	*/zsh) printf '%s\n' "${ZDOTDIR:-$HOME}/.zshrc" ;;
	*/bash)
		# Terminals on macOS open login shells, which read only the first of
		# these: a new .bash_profile would hide a .profile.
		if [ "$os" = darwin ]; then
			for f in .bash_profile .bash_login .profile; do
				if [ -e "$HOME/$f" ]; then
					printf '%s\n' "$HOME/$f"
					return 0
				fi
			done
			printf '%s\n' "$HOME/.bash_profile"
		else
			printf '%s\n' "$HOME/.bashrc"
		fi
		;;
	*/fish) printf '%s\n' "${XDG_CONFIG_HOME:-$HOME/.config}/fish/conf.d/delta-agent.fish" ;;
	*/sh | */dash | */ksh) printf '%s\n' "$HOME/.profile" ;;
	esac
}

# path_line FOLDER prints the command that puts FOLDER first on PATH.
path_line() {
	case "${SHELL:-}" in
	*/fish) printf 'set -gx PATH "%s" $PATH\n' "$1" ;;
	*) printf 'export PATH="%s:$PATH"\n' "$1" ;;
	esac
}

# add_to_path puts $dir on PATH in the startup file, once, and sets $profile to
# that file. It fails, having changed nothing, where a person has to do it.
add_to_path() {
	[ -z "$keep_path" ] || return 1
	# Under sudo the home folder and the shell may be another user's.
	[ -z "${SUDO_USER:-}" ] || return 1
	[ -n "${HOME:-}" ] || return 1
	# Characters a double-quoted string or PATH itself would not keep.
	case "$dir" in *[\"\$\`\\:]* | *"
"*) return 1 ;; esac
	profile="$(startup_file)"
	[ -n "$profile" ] || return 1
	case "$dir" in
	"$HOME"/*) line="$(path_line "\$HOME${dir#"$HOME"}")" ;;
	*) line="$(path_line "$dir")" ;;
	esac
	if [ -f "$profile" ] && grep -Fxq -e "$line" "$profile"; then return 0; fi
	mkdir -p "$(dirname "$profile")" 2>/dev/null || return 1
	# The empty line also ends a last line that has no newline.
	{ printf '\n# Added by the Delta Agent installer\n%s\n' "$line" >>"$profile"; } 2>/dev/null
}

main() {
	version="${DELTA_AGENT_INSTALL_VERSION:-}"
	dir="${DELTA_AGENT_INSTALL_DIR:-}"
	from="${DELTA_AGENT_INSTALL_FROM:-}"
	keep_path="${DELTA_AGENT_INSTALL_NO_MODIFY_PATH:-}"
	while [ $# -gt 0 ]; do
		case "$1" in
		--version) version="${2:?--version needs a version}"; shift 2 ;;
		--version=*) version="${1#*=}"; shift ;;
		--dir) dir="${2:?--dir needs a folder}"; shift 2 ;;
		--dir=*) dir="${1#*=}"; shift ;;
		--from) from="${2:?--from needs a folder or URL}"; shift 2 ;;
		--from=*) from="${1#*=}"; shift ;;
		--no-modify-path) keep_path=1; shift ;;
		-h | --help) usage; exit 0 ;;
		*) die "unknown option $1 (--version, --dir, --from, --no-modify-path)" ;;
		esac
	done
	version="${version#v}"
	[ -n "$dir" ] || dir="${HOME:?HOME is not set}/.local/bin"

	detect_platform
	tmp="$(mktemp -d 2>/dev/null || mktemp -d -t delta-agent-install)"
	trap 'rm -rf "$tmp"' EXIT
	trap 'exit 1' INT TERM

	if [ -z "$from" ] && ! filled "$RELEASES_URL"; then
		die "this copy of install.sh names no releases: use the one attached to a release, or give --from"
	fi

	if [ -n "$from" ]; then
		fetch "$(source_of SHA256SUMS)" "$tmp/SHA256SUMS" || die "no SHA256SUMS in $from"
		found="$(sed -n "s/^[0-9a-f]* [ *]${PACKAGE}_\(.*\)_${os}_${arch}\.tar\.gz$/\1/p" "$tmp/SHA256SUMS" | head -n 1)"
		[ -n "$found" ] || die "$from holds no build for $os/$arch"
		if [ -n "$version" ] && [ "$version" != "$found" ]; then
			die "$from holds $found, not $version"
		fi
		version="$found"
	else
		if [ -z "$version" ]; then
			version="$(newest_release)"
			[ -n "$version" ] || die "latest.json at $RELEASES_URL names no stable release"
		fi
		printf '%s\n' "$version" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$' ||
			die "\"$version\" is not a version (1.4.2, 1.5.0-rc.1)"
		fetch "$(source_of SHA256SUMS)" "$tmp/SHA256SUMS" || die "no release $version (or no SHA256SUMS for it)"
	fi

	name="${PACKAGE}_${version}_${os}_${arch}"
	say "Installing Delta Agent $version for $os/$arch into $dir"
	fetch "$(source_of "$name.tar.gz")" "$tmp/$name.tar.gz" || die "could not download $name.tar.gz"

	want="$(awk -v f="$name.tar.gz" '{n=$2; sub(/^\*/, "", n)} n == f {print $1}' "$tmp/SHA256SUMS")"
	[ -n "$want" ] || die "SHA256SUMS does not list $name.tar.gz"
	got="$(sha256 "$tmp/$name.tar.gz")"
	[ "$got" = "$want" ] || die "$name.tar.gz does not match SHA256SUMS (got $got): not installing"
	verify_signature

	tar -xzf "$tmp/$name.tar.gz" -C "$tmp"
	bin="$tmp/$name/$PACKAGE"
	[ -f "$bin" ] || die "$name.tar.gz holds no $PACKAGE binary"
	chmod 0755 "$bin"
	reported="$("$bin" version 2>/dev/null || true)"
	[ "$reported" = "$version" ] || die "the downloaded binary reports \"$reported\", not $version: not installing"

	mkdir -p "$dir" 2>/dev/null || die "cannot create $dir: pick another --dir, or run with sudo"
	[ -w "$dir" ] || die "cannot write to $dir: pick another --dir, or run with sudo"
	# PATH needs the folder's full name.
	case "$dir" in /*) ;; *) dir="$(CDPATH= cd "$dir" && pwd)" ;; esac
	previous=""
	stamp="$dir/.$PACKAGE.sha256"
	if [ -L "$dir/$PACKAGE" ] || [ -L "$stamp" ]; then die "refusing to replace a symlink"; fi
	if [ -e "$dir/$PACKAGE" ]; then
		[ -f "$dir/$PACKAGE" ] && [ -f "$stamp" ] && [ "$(sha256 "$dir/$PACKAGE")" = "$(cat "$stamp")" ] || die "unrecognised $PACKAGE in destination. Choose another --dir"
		previous="$("$dir/$PACKAGE" version 2>/dev/null || true)"
	fi
	# A rename over the old file: a running server keeps the binary it started from.
	stage="$(mktemp -d "$dir/.delta-agent.XXXXXX")"
	cp "$bin" "$stage/$PACKAGE"
	sha256 "$bin" >"$stage/sum"
	mv -f "$stage/$PACKAGE" "$dir/$PACKAGE"
	mv -f "$stage/sum" "$stamp"
	rmdir "$stage"

	if [ -n "$previous" ] && [ "$previous" != "$version" ]; then
		say "Upgraded $dir/$PACKAGE from $previous to $version."
		say "A server that is running keeps $previous until you restart it (delta-agent service restart, or however you run it)."
		say "Read the upgrade notes first: the release's CHANGELOG.md says which migrations it applies."
	else
		say "Installed $dir/$PACKAGE ($version)."
	fi

	case ":$PATH:" in
	*":$dir:"*)
		found="$(command -v "$PACKAGE" 2>/dev/null || true)"
		if [ -n "$found" ] && [ "$found" != "$dir/$PACKAGE" ]; then
			warn "$found comes first on PATH; remove it, or put $dir before it"
		fi
		;;
	*)
		say ""
		if add_to_path; then
			say "Added $dir to PATH in $profile: new terminals find delta-agent."
			say "In this terminal, run this first:"
		else
			say "$dir is not on PATH. Add this line to your shell's startup file, and run it in this terminal:"
		fi
		say ""
		say "  $(path_line "$dir")"
		;;
	esac
	say ""
	say "Next: delta-agent          starts the server on http://127.0.0.1:8789; the first start"
	say "                           opens your browser, signed in, on a setup that also helps"
	say "                           you install a coding agent"
	say "      delta-agent service install"
	say "                           starts it now and at every login instead, in the background"
	say "      delta-agent doctor   checks git, the agent CLIs and the runtime, and names any fix"
}

main "$@"
