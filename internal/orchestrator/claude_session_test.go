//go:build unix

package orchestrator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentbridge/fakeclaude"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/transcript"
)

// claudeTest is codexTest with a scripted `claude --print`, in a folder Claude
// was told to trust.
type claudeTest struct {
	*codexTest
	repo string
}

func newClaudeTest(t *testing.T) *claudeTest {
	t.Helper()
	c := &claudeTest{codexTest: newBridgeTest(t, transcript.AgentClaude, fakeclaude.EnvLog), repo: resolvePath(t.TempDir())}
	t.Setenv(claudeConfigDirEnvName, "")
	writeTrust(t, c.repo)
	c.serve()
	return c
}

// writeTrust has Claude's configuration trust folder and nothing else.
func writeTrust(t *testing.T, folder string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"projects": map[string]any{folder: map[string]any{"hasTrustDialogAccepted": true}}})
	if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), claudeGlobalConfigName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func (c *claudeTest) begin(id, text string, change func(*model.Task)) {
	c.t.Helper()
	c.start(id, text, func(task *model.Task) {
		task.RepoPath = c.repo
		if change != nil {
			change(task)
		}
	})
}

// said are the texts Claude got.
func (c *claudeTest) said() []string {
	var out []string
	for _, line := range strings.Split(c.received(), "\n") {
		var m struct {
			Type    string
			Message struct{ Content string }
		}
		if json.Unmarshal([]byte(line), &m) == nil && m.Type == "user" {
			out = append(out, m.Message.Content)
		}
	}
	return out
}

func TestClaudeSessionStartFollowUpAndStop(t *testing.T) {
	c := newClaudeTest(t)
	const id = "tsk_cl_start"
	c.begin(id, "say hello", nil)
	waitTaskStatus(t, c.st, id, model.TaskReview)
	run := c.lastRun(id)
	if run.Transport != model.TransportStreamJSON || run.AgentSessionID == "" {
		t.Fatalf("run = transport %q, session %q", run.Transport, run.AgentSessionID)
	}
	log := c.received()
	for _, want := range []string{`"--permission-prompt-tool","stdio"`, `"--session-id","` + run.AgentSessionID + `"`, `"states":"1"`} {
		if !strings.Contains(log, want) {
			t.Errorf("claude was not started with %s:\n%s", want, log)
		}
	}
	if _, err := c.o.SendMessage(context.Background(), id, "and once more", nil, nil); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	c.until("second message", func() bool { return len(c.said()) == 2 })
	waitTaskStatus(t, c.st, id, model.TaskReview)

	// Another conversation in the same run is the one a retry has to resume.
	if _, err := c.o.SendMessage(context.Background(), id, "/clear", nil, nil); err != nil {
		t.Fatal(err)
	}
	c.until("new conversation", func() bool {
		a, err := c.o.routeTo(run.PaneID).status(context.Background(), run.PaneID)
		return err == nil && sessionID(*a) != run.AgentSessionID
	})
	waitTaskStatus(t, c.st, id, model.TaskReview)
	if _, err := c.o.StopTask(context.Background(), id); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	waitTaskStatus(t, c.st, id, model.TaskStopped)
	c.noScreen()
}

func TestClaudeSessionAnswers(t *testing.T) {
	c := newClaudeTest(t)
	const id = "tsk_cl_ask"
	c.begin(id, "run a command", nil)
	d := c.asked(id, "")
	if d.Request == nil || d.Request.Command != "go test ./..." {
		t.Fatalf("dialog = %+v", d)
	}
	c.choose(id, d, 1, "")
	waitTaskStatus(t, c.st, id, model.TaskReview)
	if got := c.received(); !strings.Contains(got, `"updatedPermissions":[{"behavior":"allow"`) {
		t.Fatalf("the rule is missing in:\n%s", got)
	}

	send := func(text string) *model.Dialog {
		t.Helper()
		if _, err := c.o.SendMessage(context.Background(), id, text, nil, nil); err != nil {
			t.Fatal(err)
		}
		return c.asked(id, "")
	}
	d = send("edit a file")
	c.choose(id, d, len(d.Options)-1, "leave that file")
	waitTaskStatus(t, c.st, id, model.TaskReview)
	if got := c.received(); !strings.Contains(got, `the user said:\nleave that file`) {
		t.Fatalf("the words are missing in:\n%s", got)
	}

	first := send("ask a question")
	c.choose(id, first, 0, "")
	second := c.asked(id, first.ID)
	if !second.Multi {
		t.Fatalf("second page = %+v", second)
	}
	if err := c.o.AnswerDialog(context.Background(), id, DialogAnswer{DialogID: second.ID, Selected: []int{0, 2}, Text: "glow"}); err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, c.st, id, model.TaskReview)
	if got := c.received(); !strings.Contains(got, `"answers":{"Which colour?":"Blue","Which extras?":"Shadow, glow"}`) {
		t.Fatalf("the answers are missing in:\n%s", got)
	}

	d = send("make a plan")
	c.choose(id, d, 2, "")
	waitTaskStatus(t, c.st, id, model.TaskReview)

	// "No" ends the turn.
	d = send("use the tool")
	c.choose(id, d, len(d.Options)-1, "")
	waitTaskStatus(t, c.st, id, model.TaskReview)
	if got := c.received(); !strings.Contains(got, `"interrupt":true`) {
		t.Fatalf("the refusal is missing in:\n%s", got)
	}

	// What cannot be shown is refused and does not hold the turn.
	if _, err := c.o.SendMessage(context.Background(), id, "something strange", nil, nil); err != nil {
		t.Fatal(err)
	}
	c.until("refusal", func() bool { return strings.Contains(c.received(), "Delta Agent cannot answer mystery") })
	waitTaskStatus(t, c.st, id, model.TaskReview)
	c.noScreen()
}

func TestClaudeSessionInterrupt(t *testing.T) {
	c := newClaudeTest(t)
	const id = "tsk_cl_interrupt"
	c.begin(id, "work on it", nil)
	waitTaskStatus(t, c.st, id, model.TaskRunning)
	c.until("message", func() bool { return len(c.said()) == 1 })
	if err := c.o.SendKeys(context.Background(), id, []string{"esc"}); err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, c.st, id, model.TaskReview)
	c.noScreen()
}

func TestClaudeSessionSurvivesRestart(t *testing.T) {
	c := newClaudeTest(t)
	const id = "tsk_cl_restart"
	c.begin(id, "run a command", nil)
	before := c.asked(id, "")
	c.o.Close()
	c.serve()
	if err := c.o.StartReconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	after := c.asked(id, "")
	if after.ID != before.ID {
		t.Fatalf("another question after the restart: %+v", after)
	}
	c.choose(id, after, 0, "")
	waitTaskStatus(t, c.st, id, model.TaskReview)
	if said := c.said(); len(said) != 1 {
		t.Fatalf("the brief was sent again: %q", said)
	}
	c.noScreen()
}

func TestClaudeSessionCrashAndRetry(t *testing.T) {
	for id, known := range map[string]bool{"tsk_cl_resume": true, "tsk_cl_fresh": false} {
		t.Run(id, func(t *testing.T) { crashAndRetry(t, id, known) })
	}
}

func crashAndRetry(t *testing.T, id string, known bool) {
	c := newClaudeTest(t)
	if known {
		t.Setenv(fakeclaude.EnvSessions, "*")
	}
	c.begin(id, "crash now", nil)
	waitTaskStatus(t, c.st, id, model.TaskFailed)
	first := c.lastRun(id)
	if _, err := c.o.RetryTask(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	c.until("second run", func() bool { return c.lastRun(id).Attempt > first.Attempt })
	if last := c.lastRun(id); known && (!last.Resumed || last.AgentSessionID != first.AgentSessionID) {
		t.Errorf("resumed = %v, session %q after %q", last.Resumed, last.AgentSessionID, first.AgentSessionID)
	}
	c.until("call", func() bool { return strings.Contains(c.received(), `"--resume","`+first.AgentSessionID+`"`) })
	if !known {
		c.until("fresh run", func() bool {
			last := c.lastRun(id)
			return !last.Resumed && last.AgentSessionID != first.AgentSessionID
		})
	}
	c.noScreen()
}

func TestClaudeSessionUsageLimit(t *testing.T) {
	c := newClaudeTest(t)
	const id = "tsk_cl_limit"
	c.begin(id, "reach the limit", nil)
	c.until("usage limit", func() bool {
		task, err := c.st.GetTask(context.Background(), id)
		return err == nil && task.UsageLimited
	})
	c.usageShown("")
	key := claudeUsageKey{"", DefaultClaudeAccountID}
	if asks := c.o.claudeUsageAsks(context.Background(), time.Now().Add(time.Hour)); slices.Contains(asks, key) {
		t.Errorf("Claude Code is asked for usage the run reported")
	}
}

// usageShown waits for the plan usage a run reported for the own sign-in of
// the machine it ran on.
func (c *claudeTest) usageShown(runnerID string) {
	c.t.Helper()
	h, err := c.o.hostFor(runnerID)
	if err != nil {
		c.t.Fatal(err)
	}
	c.until("plan usage", func() bool {
		rows := c.o.claudeUsageRows(context.Background(), h)
		return len(rows) == 1 && rows[0].Status == limits.StatusOK && rows[0].Windows[0].Percent == 100 && rows[0].Windows[1].Percent == 40
	})
}

// The permission mode is what limits the run, so one Claude does not confirm
// fails the start.
func TestClaudeSessionPermissionMode(t *testing.T) {
	c := newClaudeTest(t)
	t.Setenv(fakeclaude.EnvMode, "bypassPermissions")
	task := model.Task{
		ID: "tsk_cl_mode", Title: "mode", Prompt: "hello", RepoPath: c.repo, AgentKind: transcript.AgentClaude,
		Status: model.TaskQueued, PermissionMode: model.PermissionAsk,
	}
	if err := c.st.CreateTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	if _, err := c.o.StartTask(context.Background(), task.ID); err == nil || !strings.Contains(err.Error(), `"default"`) {
		t.Fatalf("StartTask: %v", err)
	}
	if said := c.said(); len(said) != 0 {
		t.Fatalf("Claude got the brief: %q", said)
	}
}

// Without its terminal app Claude Code runs a repository's hooks and MCP
// servers unasked, so a folder it would ask about keeps the terminal app.
func TestClaudeAsksFirst(t *testing.T) {
	c := newClaudeTest(t)
	ctx := context.Background()
	git := func(dir string, args ...string) {
		t.Helper()
		if out, err := c.o.localHost().combined(ctx, "git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...); err != nil {
			t.Fatalf("git %q: %v: %s", args, err, out)
		}
	}
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	repo := c.repo
	git(repo, "init", "-q")
	git(repo, "commit", "-q", "--allow-empty", "-m", "x")
	sub := filepath.Join(repo, "sub")
	write(filepath.Join(sub, "a.txt"), "a")
	other := resolvePath(t.TempDir())
	wt := filepath.Join(other, "wt")
	git(repo, "worktree", "add", "-q", wt)
	plain, forged, forgedMain := filepath.Join(other, "plain"), filepath.Join(other, "forged"), filepath.Join(other, "forged-main")
	write(filepath.Join(plain, "child", "a.txt"), "a")
	link := filepath.Join(other, "link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	// A folder from elsewhere that claims to belong to the trusted one.
	pointer, err := os.ReadFile(filepath.Join(wt, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(forged, ".git"), string(pointer))
	write(filepath.Join(forgedMain, ".git"), "gitdir: "+filepath.Join(repo, ".git"))

	asks := func(folder string) string {
		m := c.o.claudeAsksFirst(ctx, c.o.localHost(), model.Task{RepoPath: folder, AgentKind: transcript.AgentClaude}, model.Run{AgentKind: transcript.AgentClaude})
		switch m {
		case nil:
			return ""
		case &msgClaudeFolderTrust:
			return "trust"
		}
		return "servers"
	}
	expect := func(what, folder, want string) {
		t.Helper()
		if got := asks(folder); got != want {
			t.Errorf("%s: asks %q, want %q", what, got, want)
		}
	}
	expect("trusted repository", repo, "")
	expect("its worktree", wt, "")
	expect("its subfolder", sub, "")
	expect("a link to it", link, "")
	expect("another folder", plain, "trust")
	expect("a forged worktree", forged, "trust")
	expect("a forged checkout", forgedMain, "trust")

	servers := `{"mcpServers":{"db":{"command":"x"}}}`
	write(filepath.Join(wt, claudeProjectFile), servers)
	expect("servers nobody decided on", wt, "servers")
	local := filepath.Join(wt, ".claude", "settings.local.json")
	write(local, `{"enabledMcpjsonServers":["other"]}`)
	expect("another server approved", wt, "servers")
	write(local, `{"enabledMcpjsonServers":["db"]}`)
	expect("the server approved", wt, "")
	git(wt, "add", "-f", local)
	ran := filepath.Join(other, "fsmonitor-ran")
	hook := filepath.Join(other, "fsmonitor")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\ntouch "+shellQuote(ran)+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	git(repo, "config", "core.fsmonitor", hook)
	expect("an approval the repository brings along", wt, "servers")
	if _, err := os.Stat(ran); err == nil {
		t.Error("the check ran a command from the repository's configuration")
	}
	git(repo, "config", "--unset", "core.fsmonitor")
	git(wt, "rm", "-q", "--cached", local)
	write(local, `{"disabledMcpjsonServers":["db"]}`)
	expect("the server refused", wt, "")
	write(local, `{}`)
	user := filepath.Join(os.Getenv("HOME"), ".claude", "settings.json")
	write(user, `{"enableAllProjectMcpServers":true}`)
	expect("all approved by the user", wt, "")
	write(user, `{}`)
	write(filepath.Join(wt, claudeProjectFile), `{broken`)
	expect("a file that cannot be read", wt, "servers")

	writeTrust(t, plain)
	expect("trust given to a plain folder", plain, "")
	expect("a folder below it", filepath.Join(plain, "child"), "trust")
	expect("the repository without trust", repo, "trust")
	if err := os.Remove(filepath.Join(os.Getenv("HOME"), claudeGlobalConfigName)); err != nil {
		t.Fatal(err)
	}
	expect("no configuration at all", plain, "trust")
}

func TestClaudeUntrustedFolderUsesTheTerminal(t *testing.T) {
	c := newClaudeTest(t)
	const id = "tsk_cl_untrusted"
	c.start(id, "say hello", nil) // a folder of its own
	if run := c.lastRun(id); run.Transport != "" {
		t.Fatalf("transport = %q", run.Transport)
	}
	if got := c.received(); got != "" {
		t.Fatalf("claude ran without its terminal app:\n%s", got)
	}
	msgs, _, err := c.st.ListMessages(context.Background(), c.lastRun(id).ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	said, _ := json.Marshal(msgs)
	if !strings.Contains(string(said), "whether you trust this folder") {
		t.Errorf("the conversation does not say why: %s", said)
	}
}

func TestClaudeOnRunner(t *testing.T) {
	c := newClaudeTest(t)
	r := putOnRunner(t, c.codexTest)
	r.connect()
	there := func(task *model.Task) { task.RepoPath, task.RunnerID = c.repo, r.id }
	const id = "tsk_cl_runner"
	r.start(id, "run a command", there)
	d := r.asked(id, "")
	if run := r.lastRun(id); run.Transport != model.TransportStreamJSON || run.RunnerID != r.id {
		t.Fatalf("run = %+v", run)
	}
	r.choose(id, d, 0, "")
	waitTaskStatus(t, r.st, id, model.TaskReview)
	if _, err := r.o.SendMessage(context.Background(), id, "reach the limit", nil, nil); err != nil {
		t.Fatal(err)
	}
	c.usageShown(r.id)
	if row := c.o.ClaudeUsageRows(context.Background())[0]; row.Status == limits.StatusOK {
		t.Errorf("the runner's usage shows for this machine: %+v", row)
	}
	r.noScreen()
}

func TestClaudeTransport(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	if got := o.runTransport(model.Task{}, transcript.AgentClaude); got != "" {
		t.Errorf("setting off: transport %q", got)
	}
	cfg := *o.cfg.Load()
	cfg.Agents.ClaudeStreamJSON = true
	o.cfg.Store(&cfg)
	current := connectMachineRunner(t, o, "rnr_new", nil, runnerapi.FeatureCodexBridge, runnerapi.FeatureClaudeBridge)
	current.rc.facts.Executable = "/opt/delta-agent"
	older := connectMachineRunner(t, o, "rnr_old", nil, runnerapi.FeatureCodexBridge)
	older.rc.facts.Executable = "/opt/delta-agent"
	for _, tt := range []struct {
		runner, kind, want string
	}{
		{"", transcript.AgentClaude, model.TransportStreamJSON},
		{"", transcript.AgentCodex, ""},
		{"rnr_new", transcript.AgentClaude, model.TransportStreamJSON},
		{"rnr_old", transcript.AgentClaude, ""},
	} {
		if got := o.runTransport(model.Task{RunnerID: tt.runner}, tt.kind); got != tt.want {
			t.Errorf("%s on %q: transport %q, want %q", tt.kind, tt.runner, got, tt.want)
		}
	}
}
