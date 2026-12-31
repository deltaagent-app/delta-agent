//go:build unix

package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

// signInRepo is a repository of a host, with exactly this credential helper.
func signInRepo(t *testing.T, host, helper string) string {
	t.Helper()
	dir := t.TempDir()
	runGitIn(t, dir, "init", "-q")
	runGitIn(t, dir, "remote", "add", "origin", "https://"+host+"/acme/shop.git")
	setHelper(t, dir, helper)
	return dir
}

func setHelper(t *testing.T, dir, helper string) {
	t.Helper()
	// The empty value drops the helpers of the machine.
	runGitIn(t, dir, "config", "--replace-all", "credential.helper", "")
	runGitIn(t, dir, "config", "--add", "credential.helper", helper)
}

func runGitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// A helper that never exits is a warning that names its host, within a bound,
// beside the hosts that do answer. It goes once the helper answers again.
func TestHungGitSignInIsAWarning(t *testing.T) {
	const hung, saved, none = `!trap "" TERM; sleep 600; :`, `!printf 'username=ci\npassword=s3cret\n'; :`, `!:`
	cfg := config.Defaults()
	cfg.Storage.DataDir = t.TempDir()
	cfg.Server.DB = filepath.Join(cfg.Storage.DataDir, "delta-agent.db")
	st, err := store.Open(cfg.Server.DB)
	if err != nil {
		t.Fatal(err)
	}
	locked := signInRepo(t, "locked.example.test", hung)
	for name, dir := range map[string]string{
		"locked": locked, "same host": signInRepo(t, "locked.example.test", hung),
		"other": signInRepo(t, "other.example.test", hung), "saved": signInRepo(t, "saved.example.test", saved),
		"none": signInRepo(t, "none.example.test", none), "no repository": t.TempDir(),
	} {
		if _, err := st.CreateProject(t.Context(), model.Project{Name: name, Path: dir}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(worktree.SetWaitsForTest(time.Minute, 3*time.Second))
	run := func() map[string]health.Check {
		t.Helper()
		var c health.Collector
		start := time.Now()
		checkSignIns(t.Context(), checkEnv{cfg: cfg, server: true}, &c)
		if took := time.Since(start); took > 30*time.Second {
			t.Errorf("the check took %s", took)
		}
		got := map[string]health.Check{}
		for _, ch := range c.Report(time.Now(), health.Options{}).Checks {
			got[ch.ID] = ch
			for _, m := range []*i18n.Msg{ch.TitleMsg, ch.SummaryMsg} {
				if m == nil {
					t.Errorf("%s lacks a message", ch.ID)
				}
			}
		}
		if all, _ := json.Marshal(got); strings.Contains(string(all), "s3cret") {
			t.Errorf("a secret is in the report: %s", all)
		}
		return got
	}

	got := run()
	for _, host := range []string{"locked.example.test", "other.example.test"} {
		ch := got["tools.git_sign_in."+host]
		if ch.Status != health.Warn || !strings.Contains(ch.Summary, host) || !strings.Contains(ch.Summary, "did not answer") ||
			ch.Fix == nil || !strings.Contains(ch.Fix.Text, "unlock the keyring") {
			t.Errorf("%s: %+v", host, ch)
		}
	}
	if ch := got["tools.git_sign_in"]; ch.Status != health.OK || !strings.Contains(ch.Summary, "saved.example.test") {
		t.Errorf("saved: %+v", ch)
	}
	if ch := got["tools.git_sign_in_missing"]; ch.Status != health.Info || !strings.Contains(ch.Summary, "none.example.test") {
		t.Errorf("missing: %+v", ch)
	}
	if len(got) != 4 {
		t.Errorf("%d checks: %+v", len(got), got)
	}

	projects, err := storedProjects(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range projects {
		if p.Name != "no repository" {
			setHelper(t, p.Path, saved)
		}
	}
	if got := run(); len(got) != 1 || got["tools.git_sign_in"].Status != health.OK {
		t.Errorf("once it answers again: %+v", got)
	}
	cfg.Network.Offline = true
	if got := run(); len(got) != 0 {
		t.Errorf("offline: %+v", got)
	}
}

// A forge CLI whose keyring hangs is told apart from one that is signed out,
// and does not hold up the other two.
func TestHungForgeCLIIsAWarning(t *testing.T) {
	forge, azure := forgeWait, azureWait
	forgeWait, azureWait = 2*time.Second, 2*time.Second
	t.Cleanup(func() { forgeWait, azureWait = forge, azure })
	t.Setenv("AZURE_DEVOPS_EXT_PAT", "")
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	write := func(cli, script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, cli), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	const hung = "trap '' TERM\necho s3cret\nsleep 600\n"
	run := func() []health.Check {
		var c health.Collector
		checkForgeCLIs(context.Background(), &c, map[worktree.Provider][]string{
			worktree.ProviderGitLab: {"gitlab.example.test"}, worktree.ProviderAzureDevOps: {"dev.azure.com"},
		})
		return c.Report(time.Now(), health.Options{}).Checks
	}
	write("gh", "exit 1\n")
	write("glab", hung)
	write("az", hung)
	got := run()
	if len(got) != 3 {
		t.Fatalf("checks %+v", got)
	}
	for i, want := range []string{"is not signed in", "sign-in to gitlab.example.test did not answer", "sign-in to dev.azure.com did not answer"} {
		if ch := got[i]; ch.Status != health.Warn || !strings.Contains(ch.Summary, want) || strings.Contains(ch.Summary+ch.Explain, "s3cret") {
			t.Errorf("check %d: %+v, want %q", i, ch, want)
		}
	}
	for _, cli := range []string{"gh", "glab", "az"} {
		write(cli, "exit 0\n")
	}
	for _, ch := range run() {
		if ch.Status != health.OK {
			t.Errorf("once it answers again: %+v", ch)
		}
	}
}
