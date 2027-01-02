package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/worktree"
)

// captureStdout runs fn with os.Stdout redirected and returns what it printed.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = old }()
	fn()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestForgeCLIChecksAreOptional(t *testing.T) {
	t.Setenv("AZURE_DEVOPS_EXT_PAT", "")
	// signedIn answers the provider's sign-in checks and fails anything else.
	signedIn := map[worktree.Provider]string{
		worktree.ProviderGitHub: "#!/bin/sh\n[ \"$1 $2\" = \"auth status\" ] || exit 2\nexit 0\n",
		worktree.ProviderGitLab: "#!/bin/sh\n[ \"$1 $2\" = \"auth status\" ] || exit 2\nexit 0\n",
		worktree.ProviderAzureDevOps: "#!/bin/sh\ncase \"$1 $2 $3\" in\n" +
			"  \"extension show --name=azure-devops\"|\"account show --output=none\") exit 0 ;;\nesac\nexit 2\n",
	}
	cases := []struct {
		name   string
		script string // empty: the CLI is not on PATH
		want   string
	}{
		{name: "missing", want: "INFO  %s (optional) not found"},
		{name: "signed out", script: "#!/bin/sh\nexit 1\n", want: "WARN  %s (optional)"},
		{name: "signed in", want: "OK    %s (optional)"},
	}
	for _, p := range worktree.CLIProviders {
		for _, tc := range cases {
			t.Run(p.CLI()+" "+tc.name, func(t *testing.T) {
				script := tc.script
				if tc.name == "signed in" {
					script = signedIn[p]
				}
				dir := t.TempDir()
				if script != "" {
					if err := os.WriteFile(filepath.Join(dir, p.CLI()), []byte(script), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				t.Setenv("PATH", dir)
				out := captureStdout(t, func() { (&health.Printer{W: os.Stdout}).Check(forgeCLICheck(context.Background(), p, nil)) })
				if p == worktree.ProviderAzureDevOps && tc.name == "missing" {
					tc.want = "WARN  %s (optional) not found"
				}
				if want := fmt.Sprintf(tc.want, p.CLI()); !strings.HasPrefix(out, want) {
					t.Fatalf("forgeCLICheck printed %q, want prefix %q", out, want)
				}
			})
		}
	}
}

// az is reported only for a project on Azure DevOps, whether it is missing or
// installed without its extension; gh and glab always are.
func TestAzureCLIIsReportedOnlyForAProjectThatNeedsIt(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	run := func(hosts map[worktree.Provider][]string) string {
		return captureStdout(t, func() { checkForgeCLIs(context.Background(), &health.Printer{W: os.Stdout}, hosts) })
	}
	azure := map[worktree.Provider][]string{worktree.ProviderAzureDevOps: {"dev.azure.com"}}
	for _, installed := range []bool{false, true} {
		if installed {
			if err := os.WriteFile(filepath.Join(dir, "az"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		out := run(map[worktree.Provider][]string{worktree.ProviderGitHub: {"github.com"}})
		if !strings.Contains(out, "gh (optional)") || !strings.Contains(out, "GitLab merge requests") || strings.Contains(out, "az") {
			t.Errorf("installed %v, no Azure DevOps project: %q", installed, out)
		}
		if out := run(azure); !strings.Contains(out, "WARN  az (optional)") || !strings.Contains(out, "Azure DevOps pull requests") {
			t.Errorf("installed %v, an Azure DevOps project: %q", installed, out)
		}
	}
}

func TestAzureCLICheck(t *testing.T) {
	cases := []struct {
		name, script, pat, want string
	}{
		{
			name:   "no extension",
			script: "#!/bin/sh\n[ \"$1\" = extension ] && exit 1\nexit 0\n",
			want:   "WARN  az (optional) %s has no azure-devops extension",
		},
		{
			name:   "not signed in",
			script: "#!/bin/sh\n[ \"$1\" = account ] && exit 1\nexit 0\n",
			want:   "WARN  az (optional) %s is not signed in\n      Opening Azure DevOps pull requests needs az login",
		},
		{
			name:   "token in the environment",
			script: "#!/bin/sh\n[ \"$1\" = account ] && exit 1\nexit 0\n",
			pat:    "token",
			want:   "OK    az (optional) %s, azure-devops extension, token in AZURE_DEVOPS_EXT_PAT",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("AZURE_DEVOPS_EXT_PAT", tc.pat)
			dir := t.TempDir()
			path := filepath.Join(dir, "az")
			if err := os.WriteFile(path, []byte(tc.script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", dir)
			out := captureStdout(t, func() {
				(&health.Printer{W: os.Stdout}).Check(forgeCLICheck(context.Background(), worktree.ProviderAzureDevOps, nil))
			})
			if want := fmt.Sprintf(tc.want, path); !strings.HasPrefix(out, want) {
				t.Fatalf("forgeCLICheck printed %q, want prefix %q", out, want)
			}
		})
	}
}
