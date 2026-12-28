#!/usr/bin/env bash
# Complete the Vite notices in the embed directory for this GOOS/GOARCH.
# The release-web job has Node only, the binary builder has Go only.
set -euo pipefail
export LC_ALL=C CGO_ENABLED=0
cd "$(dirname "$0")/.."

name=THIRD-PARTY-NOTICES.txt
web=${1:-web/dist}/$name
out=internal/api/dist/$name
fail() { echo "notices: $*" >&2; exit 1; }
[[ -s $web ]] || fail "missing $web; rebuild the web UI"
[[ ! -e $out.br && ! -e $out.gz ]] || fail "stale compressed notices; rebuild the web UI"

# One row per linked module, never the entire build/test module cache. Keep
# checkout and cache paths out of the report. Don't label a fork as upstream.
modules=$(go list -mod=readonly -deps -f '{{with .Module}}{{if not .Main}}{{if .Replace}}replacement{{else}}{{.Path}} {{.Version}}{{end}}|{{.Dir}}{{end}}{{end}}' ./cmd/delta-agent | sort -u)
goroot=$(go env GOROOT)
# Some distributions move Go's root LICENSE to a system directory. The
# vendored Go libraries also ship the Go license and patent grant.
golicense=$goroot/LICENSE
[[ -s $golicense ]] || golicense=$goroot/src/vendor/golang.org/x/crypto/LICENSE
tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT
{
    cat "$web"
    printf '\nGo runtime and standard library (%s)\n\n' "$(go env GOVERSION)"
    cat "$golicense" "$goroot/src/vendor/golang.org/x/crypto/PATENTS"
    printf '\nGo modules\n\n'
    while IFS='|' read -r module dir; do
        [[ -n $module ]] || continue
        [[ $module != replacement ]] || fail "review go.mod replacements before distributing"
        [[ -d $dir ]] || fail "module unavailable: $module"
        printf '\n===== %s =====\n' "$module"
        found=false
        # Include secondary licenses (notably sqlite, sqlite-vec and musl),
        # inherited third-party notices, patent grants and YAML's NOTICE.
        for file in "$dir"/*; do
            [[ -f $file ]] || continue
            case ${file##*/} in
                LICENSE-LOGO) continue ;; # modernc.org/memory artwork, not linked
                LICENSE*|LICENCE*|COPYING*) found=true ;;
                NOTICE*|PATENTS) ;;
                *) continue ;;
            esac
            [[ -s $file ]] || fail "empty notice: $file"
            printf '\n%s\n\n' "${file##*/}"
            cat "$file"
            printf '\n'
        done
        "$found" || fail "missing license for $module"
    done <<< "$modules"
} > "$tmp"
chmod 0644 "$tmp"
mv "$tmp" "$out"
