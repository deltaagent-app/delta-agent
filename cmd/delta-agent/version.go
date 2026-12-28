package main

import (
	"runtime/debug"
	"strings"
)

// version is the semantic version this build reports: `delta-agent version`,
// /api/health, the terminal host's ping and a runner's hello. A release build
// (scripts/release.sh), `make build` and the container image link it in with
// -ldflags "-X main.version=…" (scripts/version.sh); it stays an
// uninitialised string so that flag can set it. Any other build gets one
// from its own build information in init.
var version string

func init() {
	version = resolveVersion(version, debug.ReadBuildInfo)
}

// resolveVersion returns the version a build reports. linked is the value
// -X main.version set, if any. Without one it takes the module version Go
// stamped into the build (`go install …@v1.4.2`, or the VCS tag a go build
// of a checkout found), and otherwise 0.0.0-dev with the commit as build
// metadata. A leading v is dropped, so every form reads as semver.
func resolveVersion(linked string, buildInfo func() (*debug.BuildInfo, bool)) string {
	if v := strings.TrimSpace(linked); v != "" {
		return trimV(v)
	}
	info, ok := buildInfo()
	if !ok || info == nil {
		return "0.0.0-dev"
	}
	if v := info.Main.Version; v != "" && v != "(devel)" {
		return trimV(v)
	}
	var rev, modified string
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			modified = s.Value
		}
	}
	if rev == "" {
		return "0.0.0-dev"
	}
	if len(rev) > 7 {
		rev = rev[:7]
	}
	v := "0.0.0-dev+g" + rev
	if modified == "true" {
		v += ".dirty"
	}
	return v
}

// trimV drops the v of a tag such as v1.4.2, and leaves anything else alone.
func trimV(v string) string {
	if len(v) > 1 && v[0] == 'v' && v[1] >= '0' && v[1] <= '9' {
		return v[1:]
	}
	return v
}
