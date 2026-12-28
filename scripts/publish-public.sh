#!/bin/sh
# Publishes a commit of this repository to a separate public repository as
# one squashed commit: the commit's files and none of its history, under a
# neutral author and committer. The first publish is an orphan commit; each
# later one is a single commit on top of the public main. It never pushes.
# docs/development.md, "Publishing the public repository", has the procedure.
#
#   scripts/publish-public.sh [-n] [-f] [-r REF] [-m MESSAGE] DIR
#
#   DIR         the public repository, outside this one; created when
#               missing. Start with a new or empty directory. It never
#               gets a remote, tag or commit from this repository's
#               history: add the new public remote there and
#               push from there.
#   -r REF      the commit to publish; default main
#   -m MESSAGE  the public commit's message; default "Initial public
#               release" for the first, required for every later one
#   -n          check only: write nothing
#   -f          publish even though main of DIR has commits that were not
#               published from here (bring them into this repository first:
#               a publish replaces the whole tree)
#
# Nothing is written unless no deny pattern matches the commit's files
# (contents and paths), the message, the public identity, or a commit, tag
# or remote DIR already has; DIR is checked again once written. The
# patterns, matched without case:
#   - every author and committer email in this repository's history, and
#     every such name with a space in it (also written with . _ - or
#     nothing for the spaces) or of six or more characters
#   - the host and owner of each remote URL (host/owner and host:owner)
#   - $HOME as a path
#   - each line of the deny file, an extended regular expression: a
#     tracker's ticket ids, an employer's name. Blank lines and lines that
#     start with # are skipped.
#
# Environment:
#   PUBLISH_NAME       the public author and committer; default "Delta Agent
#                      maintainers". DIR's own config gets it too, so a tag
#                      made there names it.
#   PUBLISH_EMAIL      their address; default maintainers@delta-agent.invalid
#   PUBLISH_DENY_FILE  default .git/info/publish-deny of the main checkout,
#                      outside the tree so it is never published. It must
#                      exist, even empty, so a missing file never passes for
#                      "nothing else is private".
set -eu

cd "$(dirname "$0")/.."
# Inspect the same objects that a fetch would transfer, even if a private
# checkout uses replacement objects to hide part of its history.
export GIT_NO_REPLACE_OBJECTS=1

die() {
	echo "publish-public: $*" >&2
	exit 1
}
say() { echo "publish-public: $*"; }
usage() {
	echo "usage: scripts/publish-public.sh [-n] [-f] [-r REF] [-m MESSAGE] DIR" >&2
	exit 2
}

dry=0
force=0
ref=main
msg=""
while getopts nfr:m: opt; do
	case $opt in
	n) dry=1 ;;
	f) force=1 ;;
	r) ref=$OPTARG ;;
	m) msg=$OPTARG ;;
	*) usage ;;
	esac
done
shift $((OPTIND - 1))
[ $# -eq 1 ] || usage
dir=$1

name="${PUBLISH_NAME:-Delta Agent maintainers}"
email="${PUBLISH_EMAIL:-maintainers@delta-agent.invalid}"
common="$(git rev-parse --path-format=absolute --git-common-dir)"
top="$(git rev-parse --show-toplevel)"
deny="${PUBLISH_DENY_FILE:-$common/info/publish-deny}"
[ -f "$deny" ] || die "no deny file: see the PUBLISH_DENY_FILE instructions at the head of the script"
[ "$(git rev-parse --is-shallow-repository)" = false ] || die "use a full clone to derive identities from history"

commit="$(git rev-parse --verify -q "$ref^{commit}")" || die "$ref is not a commit"
tree="$(git rev-parse "$commit^{tree}")"

parent_dir="$(cd "$(dirname "$dir")" 2>/dev/null && pwd -P)" || die "the folder that should hold $dir does not exist"
dir="$parent_dir/$(basename "$dir")"
[ ! -L "$dir" ] || die "the destination must not be a symlink"
if [ -d "$dir" ]; then
	dir="$(cd "$dir" && pwd -P)"
fi
case "$dir/" in
"$top/"* | "$(dirname "$common")/"* | "$common/"*) die "$dir is inside this repository: pick a folder outside it" ;;
esac
if [ -e "$dir" ] && [ -n "$(ls -A "$dir")" ] && [ ! -d "$dir/.git" ]; then
	die "$dir is neither empty nor a repository of its own"
fi

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT
trap 'exit 1' INT TERM
pat="$work/patterns"

# ere prints $1 as an extended regular expression that matches it literally.
ere() { printf '%s\n' "$1" | sed 's/[][\.*^$+?(){}|]/\\&/g'; }

# owner_pattern prints a pattern for the host and owner of remote URL $1, in
# both the URL and the scp form. A local path prints nothing.
owner_pattern() {
	u=$1
	case $u in
	file://* | /* | .*) return 0 ;;
	*://*)
		u="${u#*://}"
		u="${u#*@}"
		host="${u%%/*}"
		path="${u#*/}"
		;;
	*:*)
		u="${u#*@}"
		host="${u%%:*}"
		path="${u#*:}"
		;;
	*) return 0 ;;
	esac
	host="${host%%:*}"
	owner="${path%%/*}"
	if [ -n "$host" ] && [ -n "$owner" ]; then
		printf '%s[/:]%s([^A-Za-z0-9_-]|$)\n' "$(ere "$host")" "$(ere "$owner")"
	fi
}

# The identities of this repository's history. refs/publish holds the
# commits published from here, under the public identity.
git log --exclude='refs/publish/*' --all --format='%ae%n%ce%n%an%n%cn' "$commit" >"$work/identities"
sort -u "$work/identities" >"$work/unique"
git remote >"$work/names"
while IFS= read -r r; do
	git remote get-url --all "$r"
	git remote get-url --push --all "$r"
done <"$work/names" >"$work/remotes"
{
	while IFS= read -r v; do
		case $v in
		'') ;;
		*@*) printf '(^|[^A-Za-z0-9._%%+-])%s\n' "$(ere "$v")" ;;
		*' '*) ere "$v" | sed 's/ /[ ._-]?/g' ;;
		*) if [ "${#v}" -ge 6 ]; then ere "$v"; fi ;;
		esac
	done <"$work/unique"
	while IFS= read -r u; do
		owner_pattern "$u"
	done <"$work/remotes"
	if [ -n "${HOME:-}" ] && [ "${HOME%/}" != "" ]; then
		printf '%s([^A-Za-z0-9_-]|$)\n' "$(ere "${HOME%/}")"
	fi
	awk '!/^[[:space:]]*(#|$)/' <"$deny"
} >"$work/derived"
sort -u "$work/derived" >"$pat"

found=0
problem() {
	found=1
	echo "publish-public: $*" >&2
}

# Never copy matched text (including paths and commit messages) into logs.
show_hits() {
	problem "$1 matches a deny pattern ($(wc -l <"$work/hit" | tr -d ' ') lines)"
}

# check_text LABEL: checks the text on stdin.
check_text() {
	rc=0
	grep -a -n -i -E -f "$pat" >"$work/hit" || rc=$?
	case $rc in
	0) show_hits "$1" ;;
	1) ;;
	*) die "matching $1 failed: check the deny file for invalid extended regular expressions" ;;
	esac
}

# check_tree REPO TREE LABEL: checks the paths and the files of a tree.
check_tree() {
	git -C "$1" ls-tree -r "$2" >"$work/entries"
	if awk '$2 == "commit" { found = 1 } END { exit !found }' "$work/entries"; then
		problem "$3 holds a submodule: its commit would point into a history that is not public"
	fi
	# ls-tree otherwise quotes and escapes some names before matching.
	git -C "$1" ls-tree -rz --name-only "$2" >"$work/raw"
	tr '\000' '\n' <"$work/raw" >"$work/paths"
	[ "$(wc -l <"$work/paths")" = "$(wc -l <"$work/entries")" ] || die "a path in $3 contains a newline"
	check_text "a path in $3" <"$work/paths"
	if [ -s "$work/hit" ]; then
		cut -d: -f1 "$work/hit" | sed -n '1,40s/^/  tree entry /p' >&2
		return
	fi

	# git grep skips symlinks. Also check terminal captures as displayed:
	# colour changes can split a name, path or ticket across style runs.
	awk '$1 == "120000" || /\.(ansi|out)"?$/ { print NR, $3, $1 }' "$work/entries" >"$work/extra"
	while read -r entry blob mode; do
		git -C "$1" cat-file blob "$blob" >"$work/blob"
		if [ "$mode" = 120000 ]; then
			check_text "symlink at tree entry $entry in $3" <"$work/blob"
			continue
		fi
		LC_ALL=C sed "s/$(printf '\033')\[[0-9;:]*m//g" "$work/blob" >"$work/plain"
		check_text "tree entry $entry in $3" <"$work/plain"
	done <"$work/extra"
	rc=0
	git -C "$1" grep --no-textconv --no-color --no-heading --no-break --no-column \
		-a -n -i -E -f "$pat" "$2" -- >"$work/hit" || rc=$?
	case $rc in
	0)
		show_hits "a file in $3"
		# Only print already checked paths and line numbers. Skip ambiguous
		# output (such as a path containing a colon).
		LC_ALL=C sed -n '1,40s/^[^:]*:\([^:]*:[0-9][0-9]*:\).*$/  \1 [redacted]/p' "$work/hit" >&2
		;;
	1) ;;
	*) die "searching $3 failed" ;;
	esac
}

# check_public: checks every commit, tag and remote of DIR.
check_public() {
	git -C "$dir" rev-list --all >"$work/commits"
	while IFS= read -r c; do
		git -C "$dir" log -1 --format='%an%n%ae%n%cn%n%ce%n%B' "$c" >"$work/meta"
		check_text "the identity or message of commit $c" <"$work/meta"
		check_tree "$dir" "$c^{tree}" "commit $c"
	done <"$work/commits"
	git -C "$dir" for-each-ref --format='%(refname)%0a%(taggername)%0a%(taggeremail)%0a%(contents)' refs/tags >"$work/tags"
	check_text "a public tag" <"$work/tags"
	git -C "$dir" remote -v >"$work/public-remotes"
	check_text "a public remote" <"$work/public-remotes"
}

printf '%s\n%s\n' "$name" "$email" >"$work/id"
check_text "the public identity" <"$work/id"
check_tree . "$tree" "$ref"
files="$(wc -l <"$work/paths" | tr -d ' ')"

# The public main, and whether it moved since the last publish from here.
public=""
last="$(git rev-parse -q --verify refs/publish/main || true)"
if [ -d "$dir/.git" ]; then
	if [ -z "$last" ]; then
		die "first publish requires a new or empty directory without a repository"
	fi
	[ "$(git -C "$dir" symbolic-ref -q HEAD || true)" = refs/heads/main ] || die "$dir must have main checked out"
	git -C "$dir" --no-optional-locks status --porcelain >"$work/status"
	[ ! -s "$work/status" ] || die "$dir has changes: they would be overwritten"
	public="$(git -C "$dir" rev-parse -q --verify refs/heads/main || true)"
	git -C "$dir" merge-base --is-ancestor "$last" "$public" 2>/dev/null ||
		die "public main must descend from the last published commit, even with -f"
	check_public
fi
[ "$found" = 0 ] || die "nothing written: review the selected tree, destination and deny file"
if [ -n "$public" ] && [ -n "$last" ] && [ "$public" != "$last" ] && [ "$force" = 0 ]; then
	die "main of $dir is at $public, not at $last, the last commit published from here: bring its changes into this repository, then publish with -f"
fi
if [ -n "$public" ] && [ "$(git -C "$dir" rev-parse "$public^{tree}")" = "$tree" ]; then
	say "main of $dir already has the files of $ref: nothing to publish"
	exit 0
fi

if [ -z "$msg" ]; then
	[ -z "$public" ] || die "-m is required: main of $dir already has a commit"
	msg="Initial public release"
fi
printf '%s\n' "$msg" >"$work/msg"
check_text "the message" <"$work/msg"

[ "$found" = 0 ] || die "nothing written: change the message, then run again"

if [ "$dry" = 1 ]; then
	say "would publish $ref ($commit, $files files) to $dir as ${public:+a commit on $public}${public:-an orphan commit}, by $name <$email>"
	exit 0
fi

# From here on every commit, reflog entry and tag names the public identity.
now="$(date -u +%s) +0000"
GIT_AUTHOR_NAME=$name GIT_AUTHOR_EMAIL=$email GIT_AUTHOR_DATE=$now
GIT_COMMITTER_NAME=$name GIT_COMMITTER_EMAIL=$email GIT_COMMITTER_DATE=$now
export GIT_AUTHOR_NAME GIT_AUTHOR_EMAIL GIT_AUTHOR_DATE GIT_COMMITTER_NAME GIT_COMMITTER_EMAIL GIT_COMMITTER_DATE

if [ ! -d "$dir/.git" ]; then
	git init -q -b main "$dir"
fi
git -C "$dir" config user.name "$name"
git -C "$dir" config user.email "$email"
git -C "$dir" config commit.gpgSign false
git -C "$dir" config tag.gpgSign false

if [ -n "$public" ]; then
	# The parent must be here for commit-tree; its objects are public ones.
	git fetch -q --no-tags --no-write-fetch-head "$dir" "+refs/heads/main:refs/publish/main"
	new="$(git commit-tree --no-gpg-sign -p "$public" -F "$work/msg" "$tree")"
else
	new="$(git commit-tree --no-gpg-sign -F "$work/msg" "$tree")"
fi
git update-ref -m "publish $ref" refs/publish/main "$new"
# DIR fetches only what the new commit reaches: it, its tree and the
# public commits before it.
GIT_REFLOG_ACTION=publish git -C "$dir" fetch -q --no-tags --no-write-fetch-head --update-head-ok \
	"$common" refs/publish/main:refs/heads/main
git -C "$dir" reset -q --hard main

say "published $ref ($commit, $files files) to $dir as $new"
check_public
[ "$found" = 0 ] || die "$dir does not pass: do not push it"
say "$dir passes: $(wc -l <"$work/commits" | tr -d ' ') commit(s), none naming anything a deny pattern covers"
if [ -z "$public" ]; then
	say "verify the public history and tree, then add a new, empty remote and repeat the dry run before pushing main (see docs/development.md)"
fi
