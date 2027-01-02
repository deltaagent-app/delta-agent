//go:build unix

package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"deltaagent.app/delta-agent/internal/agentbridge"
	"deltaagent.app/delta-agent/internal/agentbridge/fakeacp"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

const acpKind = "acpcli"

// newACPTest is a codexTest with a custom agent that speaks ACP.
func newACPTest(t *testing.T) *codexTest {
	t.Helper()
	c := newBridgeTest(t, acpKind, fakeacp.EnvLog)
	c.deps.Config.Agents.Custom = []config.CustomAgent{{
		Kind: acpKind, Label: "Fake ACP", Binary: acpKind, Args: []string{fakeacp.Arg},
		Protocol: "acp", Transcripts: "native",
	}}
	c.serve()
	return c
}

// acpPrompts are the texts the agent got.
func (c *codexTest) acpPrompts() []string {
	var out []string
	for _, p := range c.calls("session/prompt") {
		raw, _ := json.Marshal(p["prompt"])
		out = append(out, string(raw))
	}
	return out
}

// conversation waits until the run's messages hold every one of want, and
// returns them as JSON.
func (c *codexTest) conversation(runID string, want ...string) string {
	c.t.Helper()
	var said string
	c.until("conversation with "+strings.Join(want, ", "), func() bool {
		msgs, _, err := c.st.ListMessages(context.Background(), runID, 0, 500)
		if err != nil {
			c.t.Fatal(err)
		}
		raw, _ := json.Marshal(msgs)
		said = string(raw)
		for _, w := range want {
			if !strings.Contains(said, w) {
				return false
			}
		}
		return true
	})
	return said
}

func (c *codexTest) tell(id, text string) {
	c.t.Helper()
	if _, err := c.o.SendMessage(context.Background(), id, text, nil, nil); err != nil {
		c.t.Fatalf("SendMessage: %v", err)
	}
}

// killACP kills the agent of run: the fake names its session after its process.
func (c *codexTest) killACP(run model.Run) {
	c.t.Helper()
	pid, err := strconv.Atoi(strings.TrimPrefix(run.AgentSessionID, "ses_"))
	if err != nil {
		c.t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		c.t.Fatal(err)
	}
}

func TestACPSessionStartFollowUpAndStop(t *testing.T) {
	c := newACPTest(t)
	const id = "tsk_acp_start"
	c.start(id, "say hello", nil)
	waitTaskStatus(t, c.st, id, model.TaskReview)
	run := c.lastRun(id)
	if run.Transport != model.TransportACP || !strings.HasPrefix(run.AgentSessionID, "ses_") {
		t.Fatalf("run = transport %q, session %q", run.Transport, run.AgentSessionID)
	}
	c.conversation(run.ID, "Hello from ACP.")
	c.until("usage", func() bool { u := c.lastRun(id).Usage; return u != nil && u.Output == 60 })
	c.tell(id, "hello once more")
	c.until("second message", func() bool { return len(c.acpPrompts()) == 2 })
	waitTaskStatus(t, c.st, id, model.TaskReview)
	c.until("usage of both turns", func() bool { u := c.lastRun(id).Usage; return u != nil && u.Output == 120 })
	if _, err := c.o.StopTask(context.Background(), id); err != nil {
		t.Fatalf("StopTask: %v", err)
	}
	waitTaskStatus(t, c.st, id, model.TaskStopped)
	c.noScreen()
}

func TestACPSessionAnswers(t *testing.T) {
	c := newACPTest(t)
	const id = "tsk_acp_ask"
	c.start(id, "run a command", nil)
	d := c.asked(id, "")
	if d.Request == nil || d.Request.Command != "go test ./..." || len(d.Options) != 3 {
		t.Fatalf("dialog = %+v", d)
	}
	c.choose(id, d, 1, "")
	waitTaskStatus(t, c.st, id, model.TaskReview)
	c.conversation(c.lastRun(id).ID, "go test ./...", "ok command", "Ran the command with always.")

	c.tell(id, "edit a file")
	d = c.asked(id, d.ID)
	c.choose(id, d, 2, "")
	waitTaskStatus(t, c.st, id, model.TaskReview)
	c.conversation(c.lastRun(id).ID, "I did not run the edit.")

	// What the agent asks beside permissions is refused and holds nothing.
	c.tell(id, "read files")
	c.conversation(c.lastRun(id).ID, "-32601")
	waitTaskStatus(t, c.st, id, model.TaskReview)
	c.noScreen()
}

func TestACPSessionInterrupt(t *testing.T) {
	c := newACPTest(t)
	const id = "tsk_acp_interrupt"
	esc := func() {
		t.Helper()
		if err := c.o.SendKeys(context.Background(), id, []string{"esc"}); err != nil {
			t.Fatal(err)
		}
		waitTaskStatus(t, c.st, id, model.TaskReview)
	}
	c.start(id, "work on it", nil)
	waitTaskStatus(t, c.st, id, model.TaskRunning)
	c.until("message", func() bool { return len(c.acpPrompts()) == 1 })
	esc()

	// An open question goes with the turn.
	c.tell(id, "run a command")
	c.asked(id, "")
	esc()
	if got := c.received(); !strings.Contains(got, `"outcome":"cancelled"`) {
		t.Fatalf("the request was not cancelled:\n%s", got)
	}
	c.noScreen()
}

func TestACPSessionSurvivesRestart(t *testing.T) {
	c := newACPTest(t)
	const id = "tsk_acp_restart"
	c.start(id, "run a command", nil)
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
	run := c.lastRun(id)
	said := c.conversation(run.ID, "Ran the command with once.")
	if n := strings.Count(said, "Ran the command with once."); n != 1 {
		t.Errorf("the answer is in the conversation %d times: %s", n, said)
	}
	c.tell(id, "hello again")
	c.conversation(run.ID, "Hello from ACP.")
	if got := c.acpPrompts(); len(got) != 2 || len(c.calls("session/new")) != 1 {
		t.Fatalf("after the restart the agent received:\n%s", c.received())
	}
	c.noScreen()
}

func TestACPSessionCrashAndRetry(t *testing.T) {
	for _, tt := range []struct {
		name, opens, known, method string
	}{
		{"resume", "resume", "*", "session/resume"},
		{"load", "load", "*", "session/load"},
		{"unknown session", "resume", "", "session/resume"},
		{"cannot open sessions", "none", "*", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(fakeacp.EnvOpens, tt.opens)
			t.Setenv(fakeacp.EnvSessions, tt.known)
			c := newACPTest(t)
			const id = "tsk_acp_retry"
			go c.o.sweepLoop(t.Context())
			c.start(id, "say hello", nil)
			waitTaskStatus(t, c.st, id, model.TaskReview)
			c.conversation(c.lastRun(id).ID, "Hello from ACP.")
			c.tell(id, "run a command")
			c.asked(id, "")
			first := c.lastRun(id)
			c.killACP(first)
			waitTaskStatus(t, c.st, id, model.TaskFailed)
			if _, err := c.o.RetryTask(context.Background(), id); err != nil {
				t.Fatal(err)
			}
			waitTaskStatus(t, c.st, id, model.TaskReview)
			last := c.lastRun(id)
			resumes := tt.known != "" && tt.method != ""
			if last.Attempt == first.Attempt || last.Transport != model.TransportACP || last.Resumed != resumes ||
				(last.AgentSessionID == first.AgentSessionID) != resumes {
				t.Fatalf("second run = %+v after session %q", last, first.AgentSessionID)
			}
			if tt.method != "" {
				if got := c.calls(tt.method); len(got) != 1 || got[0]["sessionId"] != first.AgentSessionID {
					t.Fatalf("%s = %v", tt.method, got)
				}
			}
			if said := c.conversation(last.ID); strings.Contains(said, "replayed") {
				t.Errorf("what the agent replayed is in the conversation: %s", said)
			}
			c.noScreen()
		})
	}
}

// A reply that no server read before the agent ended comes from the log, at the
// next start of a server (recoverEndedTranscripts).
func TestACPSessionEndsWithoutServer(t *testing.T) {
	c := newACPTest(t)
	c.o.tr = nil // this server reads no log
	const id = "tsk_acp_gone"
	c.start(id, "say hello", nil)
	waitTaskStatus(t, c.st, id, model.TaskReview)
	run := c.lastRun(id)
	c.o.Close()
	c.killACP(run)
	c.until("the bridge's end", func() bool {
		_, err := os.Stat(agentbridge.FilesOf(c.deps.Config.Storage.DataDir, run.ID).Exit)
		return err == nil
	})
	c.serve()
	if err := c.o.StartReconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, c.st, id, model.TaskFailed)
	c.o.recoverEndedTranscripts(t.Context())
	c.conversation(run.ID, "Hello from ACP.")
	c.noScreen()
}

func TestACPSessionUsageLimit(t *testing.T) {
	c := newACPTest(t)
	const id = "tsk_acp_limit"
	c.start(id, "hit the limit", nil)
	c.until("usage limit", func() bool {
		task, err := c.st.GetTask(context.Background(), id)
		return err == nil && task.UsageLimited
	})
}

func TestACPSessionSignedOut(t *testing.T) {
	t.Setenv(fakeacp.EnvSignedOut, "1")
	c := newACPTest(t)
	const id = "tsk_acp_signed_out"
	ctx := context.Background()
	task := model.Task{ID: id, Title: "signed out", Prompt: "say hello", RepoPath: t.TempDir(), AgentKind: acpKind, Status: model.TaskQueued}
	if err := c.st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if _, err := c.o.StartTask(ctx, id); err == nil || !strings.Contains(err.Error(), "Fake ACP is not signed in") {
		t.Errorf("StartTask = %v", err)
	}
	waitTaskStatus(t, c.st, id, model.TaskFailed)
	c.noScreen()
}

// A pause holds a start and a retry, and leaves a turn that runs alone.
func TestACPSessionPause(t *testing.T) {
	c := newACPTest(t)
	ctx := context.Background()
	const id = "tsk_acp_pause"
	c.start(id, "run a command", nil)
	d := c.asked(id, "")
	mustPause(t, c.o, PauseInput{})
	c.choose(id, d, 0, "")
	waitTaskStatus(t, c.st, id, model.TaskReview)
	if _, err := c.o.StopTask(ctx, id); err != nil {
		t.Fatal(err)
	}
	var paused *PausedError
	if _, err := c.o.RetryTask(ctx, id); !errors.As(err, &paused) {
		t.Fatalf("RetryTask while paused = %v", err)
	}
	other := model.Task{ID: "tsk_acp_held", Title: "held", Prompt: "say hello", RepoPath: t.TempDir(), AgentKind: acpKind, Status: model.TaskQueued}
	if err := c.st.CreateTask(ctx, other); err != nil {
		t.Fatal(err)
	}
	if _, err := c.o.StartTask(ctx, other.ID); !errors.As(err, &paused) {
		t.Fatalf("StartTask while paused = %v", err)
	}
	if n := len(c.acpPrompts()); n != 1 {
		t.Fatalf("the agent got %d messages while paused", n)
	}
	mustResume(t, c.o, PauseInput{})
	if _, err := c.o.StartTask(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, c.st, other.ID, model.TaskReview)
}

func TestACPOnRunner(t *testing.T) {
	c := newACPTest(t)
	r := putOnRunner(t, c)
	r.connect()
	const id = "tsk_acp_runner"
	run := r.startThere(id, "run a command")
	d := r.asked(id, "")
	if run.Transport != model.TransportACP || run.RunnerID != r.id {
		t.Fatalf("run = %+v", run)
	}
	r.choose(id, d, 0, "")
	waitTaskStatus(t, r.st, id, model.TaskReview)
	r.conversation(run.ID, "Ran the command with once.")
	logs := func(data string) []string {
		got, _ := filepath.Glob(filepath.Join(data, taskScopeRootName, "*", "acp", "*"))
		return got
	}
	if there, here := logs(r.dataDir), logs(r.deps.Config.Storage.DataDir); len(there) != 1 || len(here) != 0 {
		t.Fatalf("logs on the runner %v, on the server %v", there, here)
	}
	if info, err := os.Stat(logs(r.dataDir)[0]); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("log = %v, %v", info, err)
	}
	r.noScreen()
}

// An ACP agent has no terminal app: a runner that cannot drive it refuses.
func TestACPTransport(t *testing.T) {
	c := newACPTest(t)
	o := c.o
	current := connectMachineRunner(t, o, "rnr_new", nil, runnerapi.FeatureACPBridge)
	current.rc.facts.Executable = "/opt/delta-agent"
	older := connectMachineRunner(t, o, "rnr_old", nil, runnerapi.FeatureCodexBridge, runnerapi.FeatureClaudeBridge)
	older.rc.facts.Executable = "/opt/delta-agent"
	for _, runner := range []string{"", "rnr_new", "rnr_old", "rnr_away"} {
		if got := o.runTransport(model.Task{RunnerID: runner}, acpKind); got != model.TransportACP {
			t.Errorf("transport on %q = %q", runner, got)
		}
	}
	ctx := context.Background()
	if err := o.refuseRunnerStart(ctx, model.Task{AgentKind: acpKind, RunnerID: "rnr_new"}); err != nil {
		t.Errorf("a current runner refused: %v", err)
	}
	err := o.refuseRunnerStart(ctx, model.Task{AgentKind: acpKind, RunnerID: "rnr_old"})
	if err == nil || !strings.Contains(err.Error(), "update the runner") {
		t.Errorf("an older runner = %v", err)
	}
}
