//go:build unix

package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/worktree"
)

func TestRunnerForgeRequest(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	runnerID, _ := connectTestRunnerWith(t, o, "box", testRunnerOptions{wrap: func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == runnerapi.PathRequestOpen || r.URL.Path == runnerapi.PathRequestTarget {
				data, _ := io.ReadAll(r.Body)
				if bytes.Contains(data, []byte(forgeToken)) {
					t.Error("credential sent to runner")
				}
				r.Body = io.NopCloser(bytes.NewReader(data))
			}
			next.ServeHTTP(w, r)
		})
	}})
	repo := newGitRepo(t)
	bare := filepath.Join(t.TempDir(), "origin.git")
	gitRun(t, repo, "init", "--bare", bare)
	gitRun(t, repo, "remote", "add", "origin", "git@forgejo.example:team/shop.git")
	gitRun(t, repo, "remote", "set-url", "--push", "origin", bare)
	project, err := st.CreateProject(ctx, model.Project{Name: "shop", Path: repo, RunnerID: runnerID})
	if err != nil {
		t.Fatal(err)
	}
	run := runnerWorktreeTask(t, o, project.ID, runnerID, "tsk_forge", repo)
	mustCreateConnection(t, o, ConnectionInput{Name: sp("forge"), Kind: sp("api"), URL: sp("https://forgejo.example"), Env: map[string]*string{"GITEA_TOKEN": sp(forgeToken)}})
	updates, stop := o.bus.Subscribe()
	defer stop()
	code := 401
	o.forgeTransport = handlerTransport{http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if code != 200 {
			http.Error(w, forgeToken, code)
			return
		}
		if r.Method == "GET" {
			io.WriteString(w, giteaRepo)
			return
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["head"] != run.Branch || body["base"] != "main" || body["body"] != "ship it" {
			t.Fatalf("request body %v %v", body, err)
		}
		io.WriteString(w, giteaCreated)
	})}
	if _, err = o.OpenPullRequest(ctx, "tsk_forge", PullRequestInput{}); !errors.Is(err, ErrForgeConnection) || strings.Contains(err.Error(), forgeToken) || gitOutput(t, bare, "branch", "--list", run.Branch) != "" {
		t.Fatalf("unauthorized: %v", err)
	}
	target, err := o.PullRequestTarget(ctx, "tsk_forge")
	if err != nil || target.PushURL != bare || target.PushID == "" {
		t.Fatalf("runner preview: %+v, %v", target, err)
	}
	in := PullRequestInput{Provider: "forgejo", Expected: &target.RequestDestination}
	gitRun(t, repo, "remote", "set-url", "--push", "origin", t.TempDir())
	if _, err := o.OpenPullRequest(ctx, "tsk_forge", in); !errors.Is(err, ErrConflict) {
		t.Fatalf("runner accepted a changed mirror: %v", err)
	}
	gitRun(t, repo, "remote", "set-url", "--push", "origin", bare)
	code = 200
	pr, err := o.OpenPullRequest(ctx, "tsk_forge", in)
	if err != nil || pr.URL != "https://forgejo.example/team/shop/pulls/14" || pr.Provider != worktree.ProviderGitea {
		t.Fatalf("result %+v %v", pr, err)
	}
	stored, err := st.GetRun(ctx, run.ID)
	if err != nil || stored.PRURL != pr.URL {
		t.Fatalf("stored request: %v", err)
	}
	if p := runnerEvent(t, o, "tsk_forge", "pr.opened"); p["url"] != pr.URL || strings.Contains(fmt.Sprint(p), forgeToken) {
		t.Error("unsafe or missing timeline row")
	}
	for len(updates) > 0 {
		if e := <-updates; e.Type == events.TaskUpdated && e.TaskID == "tsk_forge" && e.RunID == run.ID {
			return
		}
	}
	t.Fatal("missing task.updated")
}
