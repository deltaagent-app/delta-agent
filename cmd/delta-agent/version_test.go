package main

import (
	"runtime/debug"
	"testing"
)

func TestResolveVersion(t *testing.T) {
	info := func(main string, settings ...string) func() (*debug.BuildInfo, bool) {
		return func() (*debug.BuildInfo, bool) {
			bi := &debug.BuildInfo{Main: debug.Module{Path: "platform", Version: main}}
			for i := 0; i+1 < len(settings); i += 2 {
				bi.Settings = append(bi.Settings, debug.BuildSetting{Key: settings[i], Value: settings[i+1]})
			}
			return bi, true
		}
	}
	none := func() (*debug.BuildInfo, bool) { return nil, false }
	cases := []struct {
		name   string
		linked string
		info   func() (*debug.BuildInfo, bool)
		want   string
	}{
		{"release build", "1.4.2", none, "1.4.2"},
		{"tag linked with its v", "v1.5.0-rc.1", none, "1.5.0-rc.1"},
		{"make build between releases", "1.4.3-dev.3+g1a2b3c4", info("(devel)"), "1.4.3-dev.3+g1a2b3c4"},
		{"go install of a tag", "", info("v1.4.2"), "1.4.2"},
		{"go build of a checkout past a tag", "", info("v1.4.3-0.20261217101500-1a2b3c4d5e6f+dirty"), "1.4.3-0.20261217101500-1a2b3c4d5e6f+dirty"},
		{"go build with VCS information", "", info("(devel)", "vcs.revision", "1a2b3c4d5e6f7a8b", "vcs.modified", "false"), "0.0.0-dev+g1a2b3c4"},
		{"go build with changes", "", info("(devel)", "vcs.revision", "1a2b3c4d5e6f7a8b", "vcs.modified", "true"), "0.0.0-dev+g1a2b3c4.dirty"},
		{"no VCS information", "", info("(devel)"), "0.0.0-dev"},
		{"no build information", "", none, "0.0.0-dev"},
		{"a name that only starts with v", "vnext", none, "vnext"},
	}
	for _, c := range cases {
		if got := resolveVersion(c.linked, c.info); got != c.want {
			t.Errorf("%s: resolveVersion(%q) = %q, want %q", c.name, c.linked, got, c.want)
		}
	}
}
