//go:build linux

package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentbridge"
	"deltaagent.app/delta-agent/internal/agentbridge/fakeclaude"
	"deltaagent.app/delta-agent/internal/agentbridge/fakecodex"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/taskhome"
	"deltaagent.app/delta-agent/internal/transcript"
)

// codexInSandbox is bridgeInSandbox for Codex, signed in there.
func codexInSandbox(t *testing.T, c *codexTest, mode string) (change func(*model.Task)) {
	t.Helper()
	_, change = bridgeInSandbox(t, c, transcript.AgentCodex, fakecodex.EnvLog, mode)
	signInFile(t, c.deps.Config.Storage.DataDir, "codex", "auth.json")
	return change
}

// bridgeInSandbox puts a task in a project with the sandbox. Its agent is a
// script that keeps what it receives in its home, which is the task's own only
// when it runs in the sandbox.
func bridgeInSandbox(t *testing.T, c *codexTest, kind, logEnv, mode string) (project *model.Project, change func(*model.Task)) {
	t.Helper()
	ctx := context.Background()
	self, err := sandboxLauncher()
	if err != nil {
		t.Fatalf("build the launcher: %v", err)
	}
	bin := t.TempDir()
	script := "#!/bin/sh\n" + logEnv + "=\"$HOME/agent.log\" exec " + shellQuote(self) + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(bin, kind), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	c.deps.Config.Sandbox.ToolFolders = []string{filepath.Dir(self)}
	c.serve()
	repo := newGitRepo(t)
	project, err = c.st.CreateProject(ctx, model.Project{Name: "Atlas", Path: repo})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.o.SetProjectSandbox(ctx, project.ID, true); err != nil {
		t.Fatal(err)
	}
	return project, func(task *model.Task) {
		task.ProjectID, task.RepoPath, task.PermissionMode = project.ID, repo, mode
		c.log = filepath.Join(taskhome.Dir(c.deps.Config.Storage.DataDir, task.ID), "agent.log")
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
			spec, err := agentbridge.ReadSpec(bridgeFiles(c.o.localHost(), run.ID).Spec)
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

// Claude Code over structured messages runs in the sandbox as well, with its
// own checks off. It takes that route once a person trusted the project's
// folder and an admin accepted its warning: nobody would see either there.
func TestClaudeSessionInTheSandbox(t *testing.T) {
	needBubblewrap(t)
	ctx := context.Background()
	c := newClaudeTest(t).codexTest
	project, change := bridgeInSandbox(t, c, transcript.AgentClaude, fakeclaude.EnvLog, model.PermissionAsk)
	if _, err := c.o.SetAgentLogin(ctx, AgentLoginInput{Kind: "claude", Method: model.LoginOAuthToken, Value: heldClaudeToken}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.st.GrantFolderTrust(ctx, project.ID, transcript.AgentClaude, filepath.Clean(project.Path), time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := c.o.SetAgentNotice(ctx, model.NoticeClaudeSkipPermissions, true); err != nil {
		t.Fatal(err)
	}
	const id = "tsk_cl_box"
	c.start(id, "say hello", change)
	waitTaskStatus(t, c.st, id, model.TaskReview)
	run := c.lastRun(id)
	if run.Transport != model.TransportStreamJSON || run.Sandbox == nil {
		t.Fatalf("run = transport %q, recipe %v", run.Transport, run.Sandbox)
	}
	spec, err := agentbridge.ReadSpec(bridgeFiles(c.o.localHost(), run.ID).Spec)
	if err != nil {
		t.Fatal(err)
	}
	if !within(spec.Command, filepath.Join(c.deps.Config.Storage.DataDir, taskScopeRootName, id)) {
		t.Errorf("Claude started as %s, not through the run's wrapper", spec.Command)
	}
	if mode := claudeArg(spec.Args, "--permission-mode"); mode != "bypassPermissions" {
		t.Errorf("permission mode %q in the sandbox", mode)
	}
	got := c.received()
	if !strings.Contains(got, "say hello") || !strings.Contains(got, `"states":"1"`) {
		t.Errorf("Claude in the task's home received:\n%s", got)
	}
	if _, err := c.o.StopTask(ctx, id); err != nil {
		t.Fatal(err)
	}
	c.noScreen()
}

// What Claude Code would ask in the sandbox first keeps its terminal app there.
// Neither the operator's own configuration nor another project counts.
func TestClaudeAsksFirstInTheSandbox(t *testing.T) {
	c := newClaudeTest(t)
	ctx := context.Background()
	project, err := c.st.CreateProject(ctx, model.Project{Name: "Atlas", Path: c.repo})
	if err != nil {
		t.Fatal(err)
	}
	task := model.Task{ID: "tsk_cl_asks", ProjectID: project.ID, RepoPath: c.repo, AgentKind: transcript.AgentClaude}
	run := model.Run{ID: "run_cl_asks", TaskID: task.ID, AgentKind: transcript.AgentClaude, Sandbox: &model.SandboxRecipe{Mounts: sandboxHome{Own: true}.mounts()}}
	h := c.o.localHost().forRun(run)
	expect := func(what string, want *i18n.Message) {
		t.Helper()
		if got := c.o.claudeAsksFirst(ctx, h, task, run); got != want {
			t.Errorf("%s: asks %+v, want %+v", what, got, want)
		}
	}
	expect("a new project", &msgClaudeSkipWarning)
	settings := filepath.Join(h.home, ".claude", "settings.json")
	writeTestFile(t, settings, `{"`+claudeSkipWarning+`":true}`)
	expect("the warning accepted in that home", &msgClaudeFolderTrust)
	writeTestFile(t, settings, `{}`)
	if _, err := c.o.SetAgentNotice(ctx, model.NoticeClaudeSkipPermissions, true); err != nil {
		t.Fatal(err)
	}
	// The operator's own Claude trusts the folder (newClaudeTest).
	expect("trusted outside the sandbox only", &msgClaudeFolderTrust)
	if _, err := c.st.GrantFolderTrust(ctx, project.ID, transcript.AgentCodex, c.repo, time.Now()); err != nil {
		t.Fatal(err)
	}
	expect("trusted for another agent", &msgClaudeFolderTrust)
	if _, err := c.st.GrantFolderTrust(ctx, project.ID, transcript.AgentClaude, c.repo, time.Now()); err != nil {
		t.Fatal(err)
	}
	expect("trusted in the project", nil)
	writeTestFile(t, filepath.Join(c.repo, claudeProjectFile), `{"mcpServers":{"db":{"command":"x"}}}`)
	expect("servers nobody decided on", &msgClaudeProjectServers)
	home, _ := os.UserHomeDir()
	writeTestFile(t, filepath.Join(home, ".claude", "settings.json"), `{"enableAllProjectMcpServers":true}`)
	expect("servers approved outside the sandbox", &msgClaudeProjectServers)
	writeTestFile(t, filepath.Join(h.home, claudeGlobalConfigName), `{"projects":{"`+c.repo+`":{"enabledMcpjsonServers":["db"]}}}`)
	expect("the server approved in that home", nil)
}
