#!/usr/bin/env bash
# Print the Go packages this branch changed, one `./dir` per line.
#
# A package counts as changed when any file under its directory changed since
# the branch left the base: committed, staged, unstaged or untracked. That
# covers testdata, embedded files and migrations, which belong to the nearest
# directory above them that holds Go files. A change to go.mod or go.sum
# prints `./...`. Nothing is printed when no Go package changed (docs, web).
#
# Usage: scripts/changed-packages.sh
#   BASE=<ref>  compare with the merge base of HEAD and <ref> (default: the
#               later of the merge bases with main and origin/main)
set -euo pipefail

cd "$(git rev-parse --show-toplevel)"

if [[ -n "${BASE:-}" ]]; then
	base="$(git merge-base HEAD "$BASE")"
else
	# Of main and origin/main, take the later merge base: a branch that
	# merged a newer origin/main than the local main (or the reverse) has
	# not changed what came in with that merge.
	base=""
	for ref in main origin/main; do
		git rev-parse --verify --quiet "$ref^{commit}" >/dev/null || continue
		mb="$(git merge-base HEAD "$ref")" || continue
		if [[ -z "$base" ]] || git merge-base --is-ancestor "$base" "$mb"; then
			base="$mb"
		fi
	done
	if [[ -z "$base" ]]; then
		echo "changed-packages: no main or origin/main; set BASE=<ref>" >&2
		exit 1
	fi
fi

has_go_files() {
	compgen -G "$1/*.go" >/dev/null
}

declare -A seen=()
while IFS= read -r file; do
	[[ -n "$file" ]] || continue
	case "$file" in
	go.mod | go.sum)
		echo "./..."
		exit 0
		;;
	esac
	dir="$(dirname -- "$file")"
	while [[ "$dir" != "." ]]; do
		if [[ -d "$dir" ]] && has_go_files "$dir"; then
			seen["./$dir"]=1
			break
		fi
		dir="$(dirname -- "$dir")"
	done
done < <(
	git diff --name-only "$base"
	git ls-files --others --exclude-standard
)

if ((${#seen[@]} > 0)); then
	printf '%s\n' "${!seen[@]}" | sort
fi
