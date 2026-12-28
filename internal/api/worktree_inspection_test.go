package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/worktree"
)

func TestWorktreeExistsReturnsConflict(t *testing.T) {
	s := &Server{log: slog.New(slog.DiscardHandler)}
	rec := httptest.NewRecorder()
	s.writeError(rec, fmt.Errorf("create worktree: %w", worktree.ErrExists))
	var body errBody
	if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusConflict || body.Error.Code != "worktree_exists" {
		t.Fatalf("status/code = %d/%q, want 409/worktree_exists", rec.Code, body.Error.Code)
	}
}

func TestStartRefusesUnsafeUnrecordedWorktreeWithConflict(t *testing.T) {
	repo := newAPIRepo(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	srv, _, _ := testServerWithHerdrConfig(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})
	var created model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"prompt": "change the file", "repo_path": repo, "agent_kind": "claude",
		"autostart": false, "worktree": true,
	}, &created); code != http.StatusCreated {
		t.Fatalf("create status = %d (%+v)", code, created)
	}
	wt, err := worktree.New(root).Create(t.Context(), repo, created.ID, created.Title)
	if err != nil {
		t.Fatalf("create unrecorded worktree: %v", err)
	}
	keep := filepath.Join(wt.Path, "user.txt")
	if err := os.WriteFile(keep, []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var refusal errBody
	code := doJSON(t, "POST", srv.URL+"/api/tasks/"+created.ID+"/start", nil, &refusal)
	if code != http.StatusConflict || refusal.Error.Code != "worktree_exists" {
		t.Fatalf("start status/code = %d/%q, want 409/worktree_exists", code, refusal.Error.Code)
	}
	if data, err := os.ReadFile(keep); err != nil || string(data) != "keep me\n" {
		t.Fatalf("refused start changed the dirty checkout: %q, %v", data, err)
	}
}

func TestWorktreeInspectionFailureReturns409WithCause(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod-based permission test requires a non-root Unix user")
	}
	repo := newAPIRepo(t)
	root := filepath.Join(t.TempDir(), "worktrees")
	srv, _, st := testServerWithHerdrConfig(t, func(c *config.Config) {
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = root
	})
	var created model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks", map[string]any{
		"prompt": "change the file", "repo_path": repo, "agent_kind": "claude",
		"autostart": false, "worktree": true,
	}, &created); code != http.StatusCreated {
		t.Fatalf("create status = %d (%+v)", code, created)
	}
	var started model.TaskView
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+created.ID+"/start", nil, &started); code != http.StatusOK {
		t.Fatalf("start status = %d (%+v)", code, started)
	}
	if started.Run == nil || started.Run.WorktreePath == "" {
		t.Fatalf("started run = %+v", started.Run)
	}
	waitAPITask(t, srv.URL, created.ID, model.TaskReview)
	if code := doJSON(t, "POST", srv.URL+"/api/tasks/"+created.ID+"/stop", nil, &started); code != http.StatusOK {
		t.Fatalf("stop status = %d (%+v)", code, started)
	}

	if err := os.Chmod(root, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o755) })
	if _, err := os.Stat(started.Run.WorktreePath); !errors.Is(err, os.ErrPermission) {
		t.Fatalf("stat under chmod 000 parent = %v, want permission denied", err)
	}

	for _, tc := range []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{name: "cleanup", method: "POST", path: "/cleanup", body: map[string]any{"force": true}},
		{name: "diff", method: "GET", path: "/diff"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refusal errBody
			code := doJSON(t, tc.method, srv.URL+"/api/tasks/"+created.ID+tc.path, tc.body, &refusal)
			if code != http.StatusConflict || refusal.Error.Code != "worktree_exists" {
				t.Fatalf("status/code = %d/%q, want 409/worktree_exists", code, refusal.Error.Code)
			}
			for _, want := range []string{started.Run.WorktreePath, "permission denied"} {
				if !strings.Contains(refusal.Error.Message, want) {
					t.Fatalf("refusal missing %q: %s", want, refusal.Error.Message)
				}
			}
			if tc.name == "cleanup" && !strings.Contains(refusal.Error.Message, "restore access") {
				t.Fatalf("cleanup refusal missing restore guidance: %s", refusal.Error.Message)
			}
		})
	}
	if _, err := st.GetTask(t.Context(), created.ID); err != nil {
		t.Fatalf("refused requests removed the task: %v", err)
	}
	if _, err := st.GetRun(t.Context(), started.Run.ID); err != nil {
		t.Fatalf("refused requests removed the run: %v", err)
	}
}
