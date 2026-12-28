package main

import (
	"errors"
	"io/fs"
	"strings"
	"testing"
)

func manifestJSON(claude string) []byte {
	return []byte(`{"id":"cli:server:agent-manifests","result":{"manifests":[` +
		`{"agent":"codex","active_version":"2026.10.11.1","cached_remote_version":"2026.10.11.1",` +
		`"local_override_shadowing_remote":false,"source":"remote:/state/herdr/agent-detection/remote/codex.toml","source_kind":"remote"}` +
		claude + `]}}`)
}

func TestClaudeManifestReport(t *testing.T) {
	override := func(active, remote string) string {
		return `,{"agent":"claude","active_version":"` + active + `","cached_remote_version":"` + remote +
			`","local_override_shadowing_remote":true,"source":"/home/u/.config/herdr/agent-detection/claude.toml","source_kind":"local override"}`
	}
	plainRules := func(string) ([]byte, error) { return []byte(`id = "claude"`), nil }
	withRule := func(p string) ([]byte, error) {
		if p != "/state/herdr/agent-detection/remote/claude.toml" {
			return nil, fs.ErrNotExist
		}
		return []byte(`contains = ["Allow external CLAUDE.md file imports?"]`), nil
	}
	missing := func(string) ([]byte, error) { return nil, errors.New("no file") }
	cases := []struct {
		name   string
		claude string
		read   func(string) ([]byte, error)
		want   []string
	}{
		{name: "remote rules", read: plainRules,
			claude: `,{"agent":"claude","active_version":"2026.10.11.1","cached_remote_version":"2026.10.11.1","local_override_shadowing_remote":false,"source":"remote:/x/claude.toml","source_kind":"remote"}`,
			want:   []string{"OK    herdr claude rules 2026.10.11.1 (remote)"}},
		{name: "override current", claude: override("2026.10.11.1", "2026.10.11.1"), read: plainRules,
			want: []string{"OK    ", "local override /home/u/.config/herdr/agent-detection/claude.toml"}},
		{name: "override behind", claude: override("2026.10.11.1", "2026.10.12.1"), read: plainRules,
			want: []string{"WARN  ", "holds 2026.10.11.1 while herdr downloaded 2026.10.12.1", "Questions herdr reports as idle"}},
		{name: "override behind, remote unreadable", claude: override("2026.9.30.1", "2026.10.1.1"), read: missing,
			want: []string{"WARN  ", "rebuild"}},
		{name: "herdr detects the question", claude: override("2026.10.11.1", "2026.10.12.1"), read: withRule,
			want: []string{"WARN  ", "now detect the external-imports question", "delete the local override"}},
		{name: "no claude", read: plainRules, want: []string{"INFO  herdr has no claude"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := claudeManifestReport(manifestJSON(tc.claude), tc.read)
			for _, w := range tc.want {
				if !strings.Contains(got, w) {
					t.Errorf("report %q does not contain %q", got, w)
				}
			}
		})
	}
	if got := claudeManifestReport([]byte("not json"), plainRules); !strings.HasPrefix(got, "INFO  ") {
		t.Errorf("bad JSON: %q", got)
	}
}

func TestCompareManifestVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"2026.10.11.1", "2026.10.11.1", 0},
		{"2026.10.12.1", "2026.10.11.1", 1},
		{"2026.9.30.1", "2026.10.1.1", -1},
		{"2026.10.11.2", "2026.10.11.1", 1},
		{"2026.10.11", "2026.10.11.1", -1},
		{"", "2026.10.11.1", -1},
	}
	for _, tc := range cases {
		if got := compareManifestVersions(tc.a, tc.b); got != tc.want {
			t.Errorf("compare(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}
