//go:build unix

package runner

import (
	"bytes"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/tunnel"
)

func post(t *testing.T, r *Runner, path string, req any, resp any) int {
	t.Helper()
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body)))
	if resp != nil && rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), resp); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
	}
	if rec.Code >= 400 {
		t.Logf("%s: %d %s", path, rec.Code, rec.Body)
	}
	return rec.Code
}

// The folder picker lists directories only, visible ones first, and starts
// at the runner's home.
func TestFoldersListsDirectories(t *testing.T) {
	r := testRunner(t)
	r.home = t.TempDir()
	for _, dir := range []string{"b-src", "A-docs", ".config", "repo/.git"} {
		if err := os.MkdirAll(filepath.Join(r.home, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(r.home, "notes.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	var out runnerapi.FoldersResponse
	if code := post(t, r, runnerapi.PathFolders, runnerapi.FoldersRequest{Path: "~"}, &out); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if out.Path != r.home || out.Home != r.home || out.Git {
		t.Fatalf("listing = %+v", out)
	}
	var names []string
	for _, e := range out.Entries {
		names = append(names, e.Name)
	}
	if want := []string{"A-docs", "b-src", "repo", ".config"}; len(names) != len(want) || names[0] != want[0] || names[1] != want[1] || names[2] != want[2] || names[3] != want[3] {
		t.Fatalf("entries = %v, want %v", names, want)
	}
	var repo runnerapi.FoldersResponse
	post(t, r, runnerapi.PathFolders, runnerapi.FoldersRequest{Path: "~/repo"}, &repo)
	if !repo.Git || repo.Parent != r.home {
		t.Fatalf("repo listing = %+v", repo)
	}
	if code, errCode := call(t, r, runnerapi.PathFolders, runnerapi.FoldersRequest{Path: filepath.Join(r.home, "gone")}); code != http.StatusBadRequest || errCode != runnerapi.CodeNotFound {
		t.Fatalf("missing folder: %d %q", code, errCode)
	}
	if code, _ := call(t, r, runnerapi.PathFolders, runnerapi.FoldersRequest{Path: "relative"}); code != http.StatusBadRequest {
		t.Fatalf("relative path: %d", code)
	}
}

// The runner reports plan usage only for the agents it has among those the
// server asked for, so a server without agents gets nothing to read.
func TestLimitsReportsOnlyAskedAgentsItHas(t *testing.T) {
	r := testRunner(t)
	r.home = t.TempDir()
	r.hello = tunnel.Hello{Agents: []string{"claude"}}
	if got := r.limitKinds([]string{"codex", "claude", "claude"}); len(got) != 1 || got[0] != "claude" {
		t.Fatalf("kinds = %v", got)
	}
	var snap limits.Snapshot
	if code := post(t, r, runnerapi.PathLimits, runnerapi.LimitsRequest{Kinds: []string{"codex"}}, &snap); code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	if snap.Providers == nil || len(snap.Providers) != 0 {
		t.Fatalf("providers = %v, want none", snap.Providers)
	}
}

// The runner merges the legacy held methods with the new credentials, the
// latter winning so an old server's method-only entries still explain why a
// held sign-in cannot be read.
func TestLimitsMergesHeldCredentials(t *testing.T) {
	r := testRunner(t)
	r.home = t.TempDir()
	r.hello = tunnel.Hello{Agents: []string{"claude"}}
	var snap limits.Snapshot
	// No agent of the asked kind here: no provider is read, only the transfer.
	code := post(t, r, runnerapi.PathLimits, runnerapi.LimitsRequest{
		Kinds:      []string{"codex"},
		HeldLogins: map[string]string{"default": "api_key", "work": "oauth_token"},
		HeldCredentials: map[string]limits.HeldLogin{
			"default": {Method: "oauth_token", Value: "stored-token"},
		},
	}, &snap)
	if code != http.StatusOK {
		t.Fatalf("status %d", code)
	}
	r.usage.mu.Lock()
	got := maps.Clone(r.usage.held)
	r.usage.mu.Unlock()
	if got["default"] != (limits.HeldLogin{Method: "oauth_token", Value: "stored-token"}) {
		t.Errorf("default held login = %+v, want the new credential", got["default"])
	}
	if got["work"] != (limits.HeldLogin{Method: "oauth_token"}) {
		t.Errorf("work held login = %+v, want the legacy method", got["work"])
	}
}

func TestAgentVersionsAfterUpgrade(t *testing.T) {
	r := testRunner(t)
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	install := func(version string) {
		if err := os.WriteFile(filepath.Join(dir, "claude"), []byte("#!/bin/sh\necho "+version+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	install("2.1.1")
	r.hello = r.makeHello()
	if !r.hello.Has(runnerapi.FeatureAgentVersions) || r.hello.AgentVersions["claude"] != "2.1.1" {
		t.Fatalf("hello: %+v", r.hello)
	}
	install("2.1.2")
	for _, kind := range []string{"", "claude", "codex"} {
		var out runnerapi.AgentVersionsResponse
		if code := post(t, r, runnerapi.PathAgentVersions, runnerapi.AgentVersionsRequest{Kind: kind}, &out); code != http.StatusOK {
			t.Fatalf("status: %d", code)
		}
		if kind == "codex" {
			if len(out.Versions) != 0 {
				t.Errorf("missing CLI: %+v", out)
			}
		} else if len(out.Versions) != 1 || out.Versions["claude"] != "2.1.2" {
			t.Errorf("after upgrade: %+v", out)
		}
	}
	if code := post(t, r, runnerapi.PathAgentVersions, runnerapi.AgentVersionsRequest{Kind: "/bin/sh"}, nil); code != http.StatusBadRequest {
		t.Errorf("arbitrary executable: %d", code)
	}
}
