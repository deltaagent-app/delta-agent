//go:build unix

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
)

// Only an official release is built with the public issue tracker: a version
// tag, and on GitHub only in the project's own repository.
func TestReleaseScriptsSetIssueURL(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"release.sh", "publish-image.sh", "version.sh", "install.sh"} {
		copyReleaseScript(t, root, name)
	}
	writeTestScript(t, root, "scripts/notices.sh", "#!/bin/sh\nmkdir -p internal/api/dist\n: > internal/api/dist/THIRD-PARTY-NOTICES.txt\n")
	// The build's go is a stand-in that notes its arguments and stops there.
	writeTestScript(t, root, "stub-bin/go", "#!/bin/sh\nprintf '%s\\n' \"$*\" > \"$GO_ARGS\"\nexit 1\n")
	for name, body := range map[string]string{
		"web/dist/index.html": "<!doctype html>\n",
		"CHANGELOG.md":        "# Changelog\n\n## 1.4.2\n\n- A change.\n",
		".gitignore":          "/release/\n/internal/\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"init", "-q"}, {"add", "-A"}, {"commit", "-qm", "Release 1.4.2"}, {"tag", "v1.4.2"}} {
		if out, err := runScript(t, root, nil, "git", args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	for _, tc := range []struct {
		name, tag, repo string
		want            bool
	}{
		{"release", "v1.4.2", "", true},
		{"release on GitHub", "v1.4.2", "deltaagent-app/delta-agent", true},
		{"a fork's release", "v1.4.2", "someone/delta-agent", false},
		{"no tag", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			goArgs := filepath.Join(t.TempDir(), "go-args")
			env := []string{
				"PATH=" + filepath.Join(root, "stub-bin") + ":" + os.Getenv("PATH"), "GO_ARGS=" + goArgs,
				"TARGETS=linux/amd64", "SKIP_WEB=1", "DRY_RUN=1", "IMAGE=registry.example.com/delta-agent",
				"CI_COMMIT_TAG=", "CI_COMMIT_REF_NAME=main", "GITHUB_REF_TYPE=", "GITHUB_REPOSITORY=" + tc.repo,
			}
			var args []string
			if tc.tag != "" {
				args = []string{tc.tag}
			}
			out, _ := runScript(t, root, env, "sh", append([]string{"scripts/release.sh", "build"}, args...)...)
			built, err := os.ReadFile(goArgs)
			if err != nil {
				t.Fatalf("release.sh did not build: %v\n%s", err, out)
			}
			if got := strings.Contains(string(built), "/internal/config.defaultIssueURL="+config.PublicIssueURL+" "); got != tc.want {
				t.Errorf("release.sh sets the tracker: %v, want %v\n%s", got, tc.want, built)
			}
			out, err = runScript(t, root, env, "sh", append([]string{"scripts/publish-image.sh"}, args...)...)
			if err != nil {
				t.Fatalf("publish-image.sh: %v\n%s", err, out)
			}
			if got := strings.Contains(out, "--build-arg ISSUE_URL="+config.PublicIssueURL+" "); got != tc.want {
				t.Errorf("publish-image.sh sets the tracker: %v, want %v\n%s", got, tc.want, out)
			}
		})
	}
}
