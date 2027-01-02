//go:build unix

package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentbridge"
	"deltaagent.app/delta-agent/internal/agentbridge/fakecodex"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// codexTest runs tasks on a scripted `codex app-server` behind the real
// bridge, in the pane of a fake herdr.
type codexTest struct {
	t    *testing.T
	o    *Orchestrator
	st   *store.Store
	fake *resumeFakeHerdr
	log  string
	deps Deps

	mu   sync.Mutex
	pane *exec.Cmd
	// local, when set, is this machine's herdr: fake is a runner's then
	// (codex_runner_test.go).
	local *resumeFakeHerdr
}

func newCodexTest(t *testing.T) *codexTest {
	t.Helper()
	c := newBridgeTest(t, transcript.AgentCodex, fakecodex.EnvLog)
	c.serve()
	return c
}

// newBridgeTest makes the test for tasks of kind, whose agent this test binary
// stands in for and logs to the file logEnv names. serve starts the server.
func newBridgeTest(t *testing.T, kind, logEnv string) *codexTest {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	// A socket path has to be short.
	data, err := os.MkdirTemp("", "cx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(data) })

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, kind), []byte("#!/bin/sh\nexec "+shellQuote(self)+" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	c := &codexTest{t: t, fake: newResumeFakeHerdr(t, false), st: newTestStore(t), log: filepath.Join(data, "agent.log")}
	t.Setenv(logEnv, c.log)
	c.fake.shell = "sh"
	c.fake.onLine = c.run
	c.fake.onClose = c.closePane
	t.Cleanup(c.closePane)

	cfg := config.Defaults()
	cfg.Storage.DataDir = data
	cfg.Agents.Default = kind
	cfg.Agents.CodexAppServer, cfg.Agents.ClaudeStreamJSON = true, true
	cfg.Herdr.Session = "test"
	cfg.TaskScope.Enabled = new(bool)
	c.deps = Deps{Config: cfg, Store: c.st, Bus: events.New()}
	return c
}

// serve makes a server on the data of the test, as a restart does.
func (c *codexTest) serve() {
	c.t.Helper()
	fake := c.fake
	if c.local != nil {
		fake = c.local
	}
	client, err := herdr.New(herdr.Config{Session: "test", Socket: fake.socket})
	if err != nil {
		c.t.Fatal(err)
	}
	c.t.Cleanup(func() { _ = client.Close() })
	deps := c.deps
	deps.Herdr = client
	deps.Transcript = transcript.NewRegistry(transcript.Deps{HomeDir: c.t.TempDir()})
	c.o = New(deps)
	c.o.codexHelp = func(context.Context, string) ([]byte, error) { return []byte("Usage: codex"), nil }
	c.t.Cleanup(c.o.Close)
}

// run is the pane's shell: it runs the line that starts the bridge.
func (c *codexTest) run(line string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !strings.Contains(line, agentbridge.Subcommand) {
		return
	}
	cmd := exec.Command("/bin/sh", "-c", line)
	cmd.Env = os.Environ()
	if envs := c.fake.workspaceEnvs(); len(envs) > 0 {
		for k, v := range envs[len(envs)-1] {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		c.t.Errorf("run the typed line: %v", err)
		return
	}
	c.pane = cmd
}

// closePane ends what runs in the pane, as closing it does.
func (c *codexTest) closePane() {
	c.mu.Lock()
	cmd := c.pane
	c.pane = nil
	c.mu.Unlock()
	if cmd != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGHUP)
		_ = cmd.Wait()
	}
}

func (c *codexTest) start(id, text string, change func(*model.Task)) {
	c.t.Helper()
	task := model.Task{
		ID: id, Title: "test " + id, Prompt: text, RepoPath: c.t.TempDir(),
		AgentKind: c.deps.Config.Agents.Default, Status: model.TaskQueued,
	}
	if change != nil {
		change(&task)
	}
	if err := c.st.CreateTask(context.Background(), task); err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.o.StartTask(context.Background(), id); err != nil {
		c.t.Fatalf("StartTask: %v", err)
	}
}

// asked waits for a dialog other than the one named before.
func (c *codexTest) asked(id, before string) *model.Dialog {
	c.t.Helper()
	var d *model.Dialog
	c.until("a question", func() bool {
		view, err := c.o.GetTask(context.Background(), id)
		if err != nil {
			c.t.Fatal(err)
		}
		d = view.Dialog
		return view.Status == model.TaskNeedsInput && d != nil && d.ID != before
	})
	return d
}

func (c *codexTest) until(what string, done func() bool) {
	c.t.Helper()
	deadline := time.Now().Add(min(testWaitBound(c.t), 30*time.Second))
	for !done() {
		if time.Now().After(deadline) {
			c.t.Fatalf("no %s; the agent received:\n%s", what, c.received())
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (c *codexTest) choose(id string, d *model.Dialog, option int, text string) {
	c.t.Helper()
	if err := c.o.AnswerDialog(context.Background(), id, DialogAnswer{DialogID: d.ID, Option: &option, Text: text}); err != nil {
		c.t.Fatalf("answer %q with option %d: %v", d.Question, option, err)
	}
}

func (c *codexTest) received() string {
	raw, _ := os.ReadFile(c.log)
	return string(raw)
}

// calls are the params of every call of method Codex got.
func (c *codexTest) calls(method string) []map[string]any {
	var out []map[string]any
	for _, line := range strings.Split(c.received(), "\n") {
		var m struct {
			Method string
			Params map[string]any
		}
		if json.Unmarshal([]byte(line), &m) == nil && m.Method == method {
			out = append(out, m.Params)
		}
	}
	return out
}

func (c *codexTest) lastRun(id string) model.Run {
	c.t.Helper()
	runs, err := c.st.ListRuns(context.Background(), id)
	if err != nil || len(runs) == 0 {
		c.t.Fatalf("runs of %s: %v, %v", id, runs, err)
	}
	last := runs[0]
	for _, r := range runs {
		if r.Attempt > last.Attempt {
			last = r
		}
	}
	return last
}

// noScreen fails the test when anything read or typed into the terminal app.
func (c *codexTest) noScreen() {
	c.t.Helper()
	c.fake.mu.Lock()
	defer c.fake.mu.Unlock()
	if len(c.fake.prompts) > 0 || len(c.fake.keys) > 0 || len(c.fake.starts) > 0 {
		c.t.Fatalf("the terminal route was used: prompts %q, keys %q, starts %q", c.fake.prompts, c.fake.keys, c.fake.starts)
	}
}

func TestCodexSessionStartFollowUpAndStop(t *testing.T) {
	c := newCodexTest(t)
	const id = "tsk_cx_start"
	c.start(id, "say hello", nil)
	waitTaskStatus(t, c.st, id, model.TaskReview)

	run := c.lastRun(id)
	if run.Transport != model.TransportAppServer || run.AgentSessionID != fakecodex.ThreadID {
		t.Fatalf("run = transport %q, session %q", run.Transport, run.AgentSessionID)
	}
	started := c.calls("thread/start")
	if len(started) != 1 || started[0]["sandbox"] != "read-only" || started[0]["approvalsReviewer"] != "user" {
		t.Fatalf("thread/start = %v", started)
	}
	if _, err := c.o.SendMessage(context.Background(), id, "and once more", nil, nil); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}
	c.until("second turn", func() bool { return len(c.calls("turn/start")) == 2 })
	waitTaskStatus(t, c.st, id, model.TaskReview)
	for _, turn := range c.calls("turn/start") {
		sandbox, _ := turn["sandboxPolicy"].(map[string]any)
		if sandbox["type"] != "readOnly" || turn["approvalsReviewer"] != "user" {
			t.Fatalf("turn/start = %v", turn)
		}
	}
	files := bridgeFiles(c.o.localHost(), run.ID)
	if info, err := os.Stat(files.Spec); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("spec: %v, %v", info, err)
	}
	if _, err := c.o.StopTask(context.Background(), id); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	waitTaskStatus(t, c.st, id, model.TaskStopped)
	for _, path := range []string{files.Spec, files.Socket} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s is still there: %v", filepath.Base(path), err)
		}
	}
	if c.o.bridgeSession(run.PaneID) != nil {
		t.Error("the session outlived its run")
	}
	c.noScreen()
}

func TestCodexSessionAnswersApprovals(t *testing.T) {
	c := newCodexTest(t)
	const id = "tsk_cx_ask"
	c.start(id, "run a command", nil)
	d := c.asked(id, "")
	if d.Question != "Would you like to run the following command?" || d.Request == nil || d.Request.Command != "go test ./..." {
		t.Fatalf("dialog = %+v, request %+v", d, d.Request)
	}
	c.choose(id, d, 0, "")
	waitTaskStatus(t, c.st, id, model.TaskReview)
	if got := c.received(); !strings.Contains(got, `"result":{"decision":"accept"}`) {
		t.Fatalf("answer missing in:\n%s", got)
	}

	for _, ask := range []struct{ text, question, answer string }{
		{"edit a file", "Would you like to make the following edits?", `{"decision":"acceptForSession"}`},
		{"use the tool", `Allow the notes MCP server to run tool "echo"?`, `"persist":"session"`},
	} {
		if _, err := c.o.SendMessage(context.Background(), id, ask.text, nil, nil); err != nil {
			t.Fatal(err)
		}
		next := c.asked(id, d.ID)
		if next.Question != ask.question {
			t.Fatalf("question = %q, want %q", next.Question, ask.question)
		}
		c.choose(id, next, 1, "")
		waitTaskStatus(t, c.st, id, model.TaskReview)
		if got := c.received(); !strings.Contains(got, ask.answer) {
			t.Fatalf("%s: answer %s missing in:\n%s", ask.text, ask.answer, got)
		}
		d = next
	}
	c.noScreen()
}

func TestCodexSessionAnswersQuestions(t *testing.T) {
	c := newCodexTest(t)
	const id = "tsk_cx_question"
	c.start(id, "ask a question", nil)
	first := c.asked(id, "")
	if !first.AgentAsks || first.Title != "Question 1/2" || len(first.Options) != 3 || !first.Options[2].Note {
		t.Fatalf("first page = %+v", first)
	}
	c.choose(id, first, 2, "dark green")
	second := c.asked(id, first.ID)
	if second.Question != "Which size?" {
		t.Fatalf("second page = %+v", second)
	}
	c.choose(id, second, 1, "")
	waitTaskStatus(t, c.st, id, model.TaskReview)
	want := `"answers":{"q1":{"answers":["None of the above","user_note: dark green"]},"q2":{"answers":["L"]}}`
	if got := c.received(); !strings.Contains(got, want) {
		t.Fatalf("answers missing in:\n%s", got)
	}
	c.noScreen()
}

func TestCodexSessionInterrupt(t *testing.T) {
	c := newCodexTest(t)
	const id = "tsk_cx_interrupt"
	ctx := context.Background()
	c.start(id, "work for long", nil)
	c.until("turn", func() bool { return len(c.calls("turn/start")) == 1 })
	waitTaskStatus(t, c.st, id, model.TaskRunning)
	if err := c.o.SendKeys(ctx, id, []string{"enter"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("Enter on a run without a screen: %v", err)
	}
	c.until("interrupt", func() bool {
		if err := c.o.SendKeys(ctx, id, []string{"esc"}); err != nil {
			t.Fatalf("Esc: %v", err)
		}
		return len(c.calls("turn/interrupt")) > 0
	})
	waitTaskStatus(t, c.st, id, model.TaskReview)
	c.noScreen()
}

// A question stays answerable over a restart of the server, with the pages
// already answered.
func TestCodexSessionSurvivesRestart(t *testing.T) {
	c := newCodexTest(t)
	const id = "tsk_cx_restart"
	c.start(id, "ask a question", nil)
	first := c.asked(id, "")
	c.choose(id, first, 0, "")
	second := c.asked(id, first.ID)
	run := c.lastRun(id)

	c.o.Close()
	c.serve()
	if err := c.o.StartReconcile(context.Background()); err != nil {
		t.Fatalf("StartReconcile: %v", err)
	}
	again := c.asked(id, "")
	if again.ID != second.ID {
		t.Fatalf("dialog after the restart = %+v, want %+v", again, second)
	}
	c.choose(id, again, 0, "")
	waitTaskStatus(t, c.st, id, model.TaskReview)
	if _, err := c.o.SendMessage(context.Background(), id, "go on", nil, nil); err != nil {
		t.Fatal(err)
	}
	c.until("turn after the restart", func() bool { return len(c.calls("turn/start")) == 2 })
	waitTaskStatus(t, c.st, id, model.TaskReview)
	if got := c.lastRun(id); got.ID != run.ID || len(c.calls("thread/start")) != 1 {
		t.Fatalf("the restart started another run or conversation: %+v", got)
	}
	c.noScreen()
}

func TestCodexSessionRestartFindsAgentGone(t *testing.T) {
	c := newCodexTest(t)
	const id = "tsk_cx_gone"
	c.start(id, "work for long", nil)
	c.until("turn", func() bool { return len(c.calls("turn/start")) == 1 })
	c.o.Close()
	c.closePane()
	c.serve()
	if err := c.o.StartReconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.until("end of the run", func() bool {
		task, err := c.st.GetTask(context.Background(), id)
		return err == nil && task.Status != model.TaskRunning && task.Status != model.TaskStarting
	})
	// The run is stored right after its task.
	c.until("the run's end", func() bool { return c.lastRun(id).EndedAt != nil })
}

func TestCodexSessionCrashFailsAndRetryResumes(t *testing.T) {
	c := newCodexTest(t)
	const id = "tsk_cx_crash"
	go c.o.sweepLoop(t.Context())
	c.start(id, "say hello", nil)
	waitTaskStatus(t, c.st, id, model.TaskReview)
	// The message is taken; whether the sender still hears of the crash is a
	// matter of timing.
	if _, err := c.o.SendMessage(context.Background(), id, "crash now", nil, nil); err != nil && !agentGone(err) {
		t.Fatal(err)
	}
	waitTaskStatus(t, c.st, id, model.TaskFailed)

	t.Setenv(fakecodex.EnvRollouts, fakecodex.ThreadID)
	if _, err := c.o.RetryTask(context.Background(), id); err != nil {
		t.Fatalf("RetryTask: %v", err)
	}
	waitTaskStatus(t, c.st, id, model.TaskReview)
	resumed := c.calls("thread/resume")
	if len(resumed) != 1 || resumed[0]["threadId"] != fakecodex.ThreadID || resumed[0]["sandbox"] != "read-only" {
		t.Fatalf("thread/resume = %v", resumed)
	}
	if run := c.lastRun(id); !run.Resumed {
		t.Fatalf("run = %+v, want resumed", run)
	}
}

// A conversation Codex no longer has starts afresh, once.
func TestCodexSessionResumeFallsBack(t *testing.T) {
	c := newCodexTest(t)
	const id = "tsk_cx_fallback"
	c.start(id, "say hello", nil)
	waitTaskStatus(t, c.st, id, model.TaskReview)
	if _, err := c.o.StopTask(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if _, err := c.o.RetryTask(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, c.st, id, model.TaskReview)
	if len(c.calls("thread/resume")) != 1 || len(c.calls("thread/start")) != 2 {
		t.Fatalf("Codex received:\n%s", c.received())
	}
	if run := c.lastRun(id); run.Resumed || run.Transport != model.TransportAppServer {
		t.Fatalf("run = %+v, want a fresh structured one", run)
	}
}

func TestCodexSessionUsageLimit(t *testing.T) {
	c := newCodexTest(t)
	const id = "tsk_cx_limit"
	c.start(id, "hit the limit", nil)
	c.until("usage limit on the task", func() bool {
		task, err := c.st.GetTask(context.Background(), id)
		return err == nil && task.UsageLimited
	})
}

// What the permission mode allows reaches Codex with every turn, and a start
// whose arguments or answer do not fit fails.
func TestCodexSessionPermissionMode(t *testing.T) {
	c := newCodexTest(t)
	t.Setenv(fakecodex.EnvConfig, `{"approvals_reviewer":"auto_review","sandbox_mode":"danger-full-access"}`)
	const id = "tsk_cx_mode"
	c.start(id, "say hello", func(task *model.Task) { task.PermissionMode = model.PermissionReadOnly })
	waitTaskStatus(t, c.st, id, model.TaskReview)
	turn := c.calls("turn/start")[0]
	if sandbox, _ := turn["sandboxPolicy"].(map[string]any); sandbox["type"] != "readOnly" {
		t.Fatalf("read-only task ran with %v", turn)
	}
}

func TestCodexSessionRule(t *testing.T) {
	c := newCodexTest(t)
	const id = "tsk_cx_twice"
	// The same command asked for twice is two dialogs.
	c.start(id, "run a command", nil)
	first := c.asked(id, "")
	c.choose(id, first, 0, "")
	waitTaskStatus(t, c.st, id, model.TaskReview)
	if _, err := c.o.SendMessage(context.Background(), id, "command again", nil, nil); err != nil {
		t.Fatal(err)
	}
	second := c.asked(id, first.ID)
	option := 0
	err := c.o.AnswerDialog(context.Background(), id, DialogAnswer{DialogID: first.ID, Option: &option})
	if !errors.Is(err, ErrDialogChanged) {
		t.Fatalf("answer to the earlier request: %v", err)
	}
	if err := c.o.AnswerDialog(context.Background(), id, DialogAnswer{DialogID: second.ID, Cancel: true}); err != nil {
		t.Fatal(err)
	}
	c.until("cancel", func() bool { return strings.Contains(c.received(), `{"decision":"cancel"}`) })
}

func TestCodexTransportOnlyWhenOn(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	if got := o.runTransport(model.Task{}, transcript.AgentCodex); got != "" {
		t.Errorf("setting off: transport %q", got)
	}
	cfg := *o.cfg.Load()
	cfg.Agents.CodexAppServer = true
	o.cfg.Store(&cfg)
	current := connectMachineRunner(t, o, "rnr_new", nil, runnerapi.FeatureCodexBridge)
	current.rc.facts.Executable = "/opt/delta-agent"
	older := connectMachineRunner(t, o, "rnr_old", nil)
	older.rc.facts.Executable = "/opt/delta-agent"
	connectMachineRunner(t, o, "rnr_nobinary", nil, runnerapi.FeatureCodexBridge)
	for _, tt := range []struct {
		task model.Task
		kind string
		want string
	}{
		{model.Task{}, transcript.AgentCodex, model.TransportAppServer},
		{model.Task{}, transcript.AgentClaude, ""},
		{model.Task{RunnerID: "rnr_new"}, transcript.AgentCodex, model.TransportAppServer},
		{model.Task{RunnerID: "rnr_new"}, transcript.AgentClaude, ""},
		{model.Task{RunnerID: "rnr_old"}, transcript.AgentCodex, ""},
		{model.Task{RunnerID: "rnr_nobinary"}, transcript.AgentCodex, ""},
		{model.Task{RunnerID: "rnr_away"}, transcript.AgentCodex, ""},
	} {
		if got := o.runTransport(tt.task, tt.kind); got != tt.want {
			t.Errorf("runTransport(%+v, %s) = %q, want %q", tt.task.RunnerID, tt.kind, got, tt.want)
		}
	}
}
