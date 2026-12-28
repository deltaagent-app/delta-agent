#!/bin/sh
# The public website: the home page and documentation on deltaagent.app and the
# demo on demo.deltaagent.app, two Cloudflare Workers that only serve files.
# docs/development.md, "The public website", has the procedure.
#
#   scripts/site.sh build [VERSION]  writes deploy/site/out/{site,demo}
#   scripts/site.sh check            links, routes and third-party requests of that build
#   scripts/site.sh preview [PORT]   serves it with Cloudflare's runtime
#   scripts/site.sh ready            says whether that build may be deployed; changes nothing
#   scripts/site.sh deploy           ready, then publishes it, the demo first
#   scripts/site.sh verify           the same checks as check, against the live site
#
# Environment:
#   SITE_OPERATOR_NAME, SITE_OPERATOR_ADDRESS, SITE_CONTACT_EMAIL
#                    who runs the site, for its privacy page (build). A build
#                    that lacks one is not ready.
#   SKIP_WEB=1       build with the web/dist-demo that is there
#   CLOUDFLARE_API_TOKEN, CLOUDFLARE_ACCOUNT_ID
#                    for deploy; without them cf uses its own sign-in
#   GO_IMPORT_ROUTED=1
#                    without a token: you checked that the go-import Worker has
#                    the route deltaagent.app/delta-agent*
set -eu
cd "$(dirname "$0")/.."
tools=$PWD/deploy/site
out=$tools/out
export CF_SEND_TELEMETRY=false

die() { echo "site: $*" >&2; exit 1; }

install_tools() {
	[ -x "$tools/node_modules/.bin/cf" ] || (cd "$tools" && npm ci --ignore-scripts --no-audit --no-fund)
}
need_build() {
	[ -f "$out/site/index.html" ] && [ -f "$out/demo/index.html" ] || die "nothing built: run scripts/site.sh build"
}

build() {
	version=${1:-$(scripts/version.sh)}
	version=${version#v}
	rm -rf "$out"
	mkdir -p "$out"
	go run ./cmd/docs -hosted -out "$out/site" -version "$version"
	if [ "${SKIP_WEB:-}" != 1 ]; then
		[ -d web/node_modules ] || (cd web && npm ci --no-audit --no-fund)
		(cd web && npm run build:demo)
	fi
	cp -R web/dist-demo "$out/demo"
	cp "$tools/demo/_headers" "$out/demo/_headers"
	echo "site: built $version in deploy/site/out"
}

# The site's route matches the module path as well. Without the go-import
# Worker's more specific route, deploying the site breaks `go install`.
check_go_import_route() {
	if [ -z "${CLOUDFLARE_API_TOKEN:-}" ]; then
		[ "${GO_IMPORT_ROUTED:-}" = 1 ] ||
			die "check that the go-import Worker has the route deltaagent.app/delta-agent*, then set GO_IMPORT_ROUTED=1"
		return 0
	fi
	api=https://api.cloudflare.com/client/v4/zones
	zone=$(api_get "$api?name=deltaagent.app" | jq -er '.result[0].id') ||
		die "the token cannot read the zone deltaagent.app"
	api_get "$api/$zone/workers/routes" |
		jq -e '.result | any(.pattern == "deltaagent.app/delta-agent*" and .script == "deltaagent-app-go-import")' >/dev/null ||
		die "the go-import Worker has no route deltaagent.app/delta-agent*: deploy it first"
}
# The token goes in on standard input, never in the arguments.
api_get() {
	printf 'Authorization: Bearer %s\n' "$CLOUDFLARE_API_TOKEN" |
		curl -fsS --proto '=https' --max-time 20 -H @- "$1"
}

ready() {
	need_build
	if grep -rqF '[TO FILL IN:' "$out/site"; then
		die "the privacy page lacks the operator's details: set SITE_OPERATOR_NAME, SITE_OPERATOR_ADDRESS and SITE_CONTACT_EMAIL and build again"
	fi
	check_go_import_route
	echo "site: ready to deploy"
}

deploy() {
	ready
	install_tools
	for name in demo site; do
		(cd "$tools/$name" && ../node_modules/.bin/cf deploy "../out/$name")
	done
}

# A new custom domain takes a while to get its certificate.
verify() {
	install_tools
	for attempt in 1 2 3 4 5; do
		node "$tools/check.mjs" --live && return 0
		echo "site: attempt $attempt failed" >&2
		[ "$attempt" = 5 ] || sleep 20
	done
	die "the live site fails its checks; docs/development.md says how to roll back"
}

command=${1:-}
[ $# -eq 0 ] || shift
case "$command" in
	build) build "$@" ;;
	check) need_build; install_tools; node "$tools/check.mjs" ;;
	preview) need_build; install_tools; exec node "$tools/preview.mjs" "$@" ;;
	ready) ready ;;
	deploy) deploy ;;
	verify) verify ;;
	*) die "usage: scripts/site.sh build [VERSION] | check | preview [PORT] | ready | deploy | verify" ;;
esac
