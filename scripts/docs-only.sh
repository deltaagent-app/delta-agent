#!/usr/bin/env bash
# Print `true` when every file that differs between BASE and HEAD is
# documentation, and `false` for anything else, an empty difference included.
# CI then runs `make verify-docs` in place of the full checks
# (.github/workflows/ci.yml), so an unknown path has to count as code. When git
# cannot compare the two it fails and prints nothing.
#
# Markdown elsewhere (testdata, the sample project, glossary translations) is
# input of a package or the UI: code. macos.yml's paths-ignore is the same list.
#
# Usage: scripts/docs-only.sh BASE
set -euo pipefail

base="${1:?usage: scripts/docs-only.sh BASE}"
cd "$(git rev-parse --show-toplevel)"

# --no-renames: code moved into docs/ also lists the path it left. A name git
# has to quote starts with a quotation mark, so it matches nothing below.
files="$(git diff --name-only --no-renames "$base" HEAD --)"

docs_only=false
while IFS= read -r file; do
	case "$file" in
	docs/*.md | docs/site.json | docs/user/assets/* | .github/*.md) docs_only=true ;;
	*/*) docs_only=false && break ;;
	*.md) docs_only=true ;;
	*) docs_only=false && break ;;
	esac
done <<<"$files"

if [[ "$docs_only" == true ]]; then
	echo "docs-only: only documentation changed" >&2
else
	echo "docs-only: not only documentation: ${file:-nothing changed}" >&2
fi
echo "$docs_only"
