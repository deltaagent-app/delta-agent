//go:build linux

package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/codexbridge"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/taskhome"
)

// codexInSandbox puts id's task in a project with the sandbox. Codex is a
// script that keeps what it receives in its home, which is the task's own only
// when it runs in the sandbox.
func codexInSandbox(t *testing.T, c *codexTest, mode string) (change func(*model.Task)) {
	t.Helper()
	ctx := context.Background()
	self, err := sandboxLauncher()
	if err != nil {
		t.Fatalf("build the launcher: %v", err)
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nFAKE_CODEX_LOG=\"$HOME/codex.log\" exec " + shellQuote(self) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, "codex"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	c.deps.Config.Sandbox.ToolFolders = []string{filepath.Dir(self)}
	c.serve()
	signInFile(t, c.deps.Config.Storage.DataDir, "codex", "auth.json")
	repo := newGitRepo(t)
	project, err := c.st.CreateProject(ctx, model.Project{Name: "Atlas", Path: repo})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.o.SetProjectSandbox(ctx, project.ID, true); err != nil {
		t.Fatal(err)
	}
	return func(task *model.Task) {
		task.ProjectID, task.RepoPath, task.PermissionMode = project.ID, repo, mode
		c.log = filepath.Join(taskhome.Dir(c.deps.Config.Storage.DataDir, task.ID), "codex.log")
	}
}

// Over structured messages Codex starts through the same wrapper as its
// terminal app, so in a project with the sandbox it runs in there, with its
// own sandbox and questions off.
func TestCodexSessionInTheSandbox(t *testing.T) {
	needBubblewrap(t)
	for mode, search := range map[string]bool{model.PermissionAsk: true, model.PermissionSandbox: false} {
		t.Run(mode, func(t *testing.T) {
			c := newCodexTest(t)
			const id = "tsk_cx_box"
			c.start(id, "say hello", codexInSandbox(t, c, mode))
			waitTaskStatus(t, c.st, id, model.TaskReview)
			run := c.lastRun(id)
			if run.Transport != model.TransportAppServer || run.Sandbox == nil {
				t.Fatalf("run = transport %q, recipe %v", run.Transport, run.Sandbox)
			}
			spec, err := codexbridge.ReadSpec(codexFiles(c.o.localHost(), run.ID).Spec)
			if err != nil {
				t.Fatal(err)
			}
			if !within(spec.Command, filepath.Join(c.deps.Config.Storage.DataDir, taskScopeRootName, id)) {
				t.Errorf("Codex started as %s, not through the run's wrapper", spec.Command)
			}
			if off := slices.ContainsFunc(spec.Args, func(a string) bool { return strings.HasPrefix(a, "web_search=") }); off == search {
				t.Errorf("arguments %q, want the web search on: %v", spec.Args, search)
			}
			turns := c.calls("turn/start")
			if len(turns) != 1 {
				t.Fatalf("Codex got no turn in the task's home; received:\n%s", c.received())
			}
			if policy, _ := turns[0]["sandboxPolicy"].(map[string]any); policy["type"] != "dangerFullAccess" || turns[0]["approvalPolicy"] != "never" {
				t.Errorf("turn/start = %v", turns[0])
			}
			if _, err := c.o.StopTask(context.Background(), id); err != nil {
				t.Fatal(err)
			}
			c.noScreen()
		})
	}
}

// A sandbox that does not start fails the start on this route too.
func TestCodexSessionWithoutASandboxFails(t *testing.T) {
	c := newCodexTest(t)
	stubBwrap(t, "")
	change := codexInSandbox(t, c, model.PermissionAsk)
	task := model.Task{ID: "tsk_cx_nobox", Title: "x", Prompt: "say hello", AgentKind: "codex", Status: model.TaskQueued}
	change(&task)
	if err := c.st.CreateTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	_, err := c.o.StartTask(context.Background(), task.ID)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil || !strings.Contains(err.Error(), "bubblewrap") || c.pane != nil {
		t.Errorf("StartTask = %v; something was started: %v", err, c.pane != nil)
	}
}
