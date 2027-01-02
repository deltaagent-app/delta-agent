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
	"deltaagent.app/delta-agent/internal/subtasks"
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

// The values of the connections that connections makes.
const (
	acpEnvSecret    = "stdio-secret-value"
	acpHeaderSecret = "header-secret-value"
	acpAPISecret    = "api-secret-value"

	acpFiles  = `{"args":["--root","/srv"],"command":"files-mcp","env":[{"name":"FILES_TOKEN","value":"` + acpEnvSecret + `"}],"name":"files"}`
	acpRemote = `{"headers":[{"name":"Authorization","value":"Bearer ` + acpHeaderSecret + `"}],"name":"remote","type":"http","url":"https://mcp.example.com/mcp"}`
	acpLegacy = `{"headers":[],"name":"legacy","type":"sse","url":"https://old.example.com/sse"}`
)

// connections makes a connection of every kind.
func (c *codexTest) connections() {
	c.t.Helper()
	mustCreateConnection(c.t, c.o, ConnectionInput{
		Name: sp("files"), Kind: sp("mcp"), Command: sp("files-mcp"), Args: &[]string{"--root", "/srv"},
		Env: map[string]*string{"FILES_TOKEN": sp(acpEnvSecret)}, AutoApproveTools: bp(true),
	})
	mustCreateConnection(c.t, c.o, ConnectionInput{
		Name: sp("remote"), Kind: sp("mcp"), URL: sp("https://mcp.example.com/mcp"),
		Headers: map[string]*string{"Authorization": sp("Bearer " + acpHeaderSecret)},
	})
	mustCreateConnection(c.t, c.o, ConnectionInput{
		Name: sp("legacy"), Kind: sp("mcp"), Transport: sp("sse"), URL: sp("https://old.example.com/sse"),
	})
	mustCreateConnection(c.t, c.o, ConnectionInput{
		Name: sp("stripe"), Kind: sp("api"), Env: map[string]*string{"STRIPE_KEY": sp(acpAPISecret)},
	})
}

// opened are the MCP servers of the last call of method, by commas in the
// order files, remote, legacy.
func (c *codexTest) opened(method string) string {
	c.t.Helper()
	calls := c.calls(method)
	if len(calls) == 0 {
		c.t.Fatalf("no %s", method)
	}
	servers, ok := calls[len(calls)-1]["mcpServers"].([]any)
	if !ok {
		c.t.Fatalf("%s has no list of MCP servers", method)
	}
	var out []string
	for _, name := range []string{"files", "remote", "legacy"} {
		for _, s := range servers {
			if s.(map[string]any)["name"] == name {
				raw, _ := json.Marshal(s)
				out = append(out, string(raw))
			}
		}
	}
	if len(out) != len(servers) {
		c.t.Fatalf("MCP servers = %v", servers)
	}
	return strings.Join(out, ",")
}

// models are the models the agent was told to use.
func (c *codexTest) models() string {
	var out []string
	for _, p := range c.calls("session/set_config_option") {
		out = append(out, p["value"].(string))
	}
	return strings.Join(out, ",")
}

// timeline is the task's events of type typ, as JSON; "" is every type.
func (c *codexTest) timeline(id, typ string) []string {
	c.t.Helper()
	events, err := c.st.ListEvents(context.Background(), id, 0)
	if err != nil {
		c.t.Fatal(err)
	}
	var out []string
	for _, e := range events {
		if typ == "" || e.Type == typ {
			raw, _ := json.Marshal(e)
			out = append(out, string(raw))
		}
	}
	return out
}

// noSecret fails the test when a value of a connection is anywhere but in
// what the agent got.
func (c *codexTest) noSecret(id string) {
	c.t.Helper()
	ctx := context.Background()
	task, err := c.st.GetTask(ctx, id)
	if err != nil {
		c.t.Fatal(err)
	}
	runs, err := c.st.ListRuns(ctx, id)
	if err != nil {
		c.t.Fatal(err)
	}
	stored, _ := json.Marshal(map[string]any{"task": task, "runs": runs})
	places := map[string]string{"task and runs": string(stored), "timeline": strings.Join(c.timeline(id, ""), "\n")}
	for _, run := range runs {
		msgs, _, err := c.st.ListMessages(ctx, run.ID, 0, 500)
		if err != nil {
			c.t.Fatal(err)
		}
		raw, _ := json.Marshal(msgs)
		places["conversation of "+run.ID] = string(raw)
	}
	for _, line := range strings.Split(c.received(), "\n") {
		if strings.HasPrefix(line, `{"args"`) {
			places["argv"] += line
		}
	}
	_ = filepath.WalkDir(c.deps.Config.Storage.DataDir, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() && path != c.log {
			raw, _ := os.ReadFile(path)
			places[path] = string(raw)
		}
		return nil
	})
	for place, text := range places {
		for _, v := range []string{acpEnvSecret, acpHeaderSecret} {
			if strings.Contains(text, v) {
				c.t.Errorf("%s holds %q", place, v)
			}
		}
	}
}

// A task's connections and model reach a new session and one a retry opens.
func TestACPSessionConnectionsAndModel(t *testing.T) {
	for _, tt := range []struct{ name, opens, method, mcp, models, servers string }{
		{"resume", "resume", "session/resume", "http,sse", "fake/one,fake/two", acpFiles + "," + acpRemote + "," + acpLegacy},
		{"load, grouped models, no sse", "load", "session/load", "http", "fake/one|fake/other,fake/more|fake/two", acpFiles + "," + acpRemote},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(fakeacp.EnvOpens, tt.opens)
			t.Setenv(fakeacp.EnvSessions, "*")
			t.Setenv(fakeacp.EnvMCP, tt.mcp)
			t.Setenv(fakeacp.EnvModels, tt.models)
			c := newACPTest(t)
			c.connections()
			const id = "tsk_acp_passes"
			go c.o.sweepLoop(t.Context())
			c.start(id, "say hello", func(task *model.Task) { task.AgentModel = "fake/two" })
			waitTaskStatus(t, c.st, id, model.TaskReview)
			first := c.lastRun(id)
			c.conversation(first.ID, "Hello from ACP.")
			if got := c.opened("session/new"); got != tt.servers {
				t.Errorf("new session: MCP servers = %s", got)
			}
			if got := c.models(); got != "fake/two" {
				t.Errorf("new session: models set = %q", got)
			}
			c.until("the chosen model in the usage", func() bool { u := c.lastRun(id).Usage; return u != nil && u.Model == "fake/two" })

			c.tell(id, "run a command")
			c.asked(id, "")
			c.killACP(first)
			waitTaskStatus(t, c.st, id, model.TaskFailed)
			if _, err := c.o.RetryTask(context.Background(), id); err != nil {
				t.Fatal(err)
			}
			waitTaskStatus(t, c.st, id, model.TaskReview)
			if last := c.lastRun(id); !last.Resumed {
				t.Fatalf("second run = %+v", last)
			}
			if got := c.opened(tt.method); got != tt.servers {
				t.Errorf("%s: MCP servers = %s", tt.method, got)
			}
			if got := c.models(); got != "fake/two,fake/two" {
				t.Errorf("%s: models set = %q", tt.method, got)
			}

			loaded := c.timeline(id, "connections.loaded")
			if len(loaded) != 2 {
				t.Fatalf("connections.loaded = %v", loaded)
			}
			for _, e := range loaded {
				if !strings.Contains(e, `"files"`) || !strings.Contains(e, `"stripe"`) || strings.Contains(e, "auto_approved") ||
					!strings.Contains(e, "without auto-approved tools") || strings.Contains(e, "has no sse transport") != (tt.mcp == "http") {
					t.Errorf("connections.loaded = %s", e)
				}
			}
			c.noSecret(id)
			c.noScreen()
		})
	}
}

// What an agent cannot do is said in the conversation, and the task goes on.
func TestACPSessionUnsupported(t *testing.T) {
	t.Setenv(fakeacp.EnvModels, "none")
	c := newACPTest(t)
	c.connections()
	const id = "tsk_acp_plain"
	c.start(id, "say hello", func(task *model.Task) { task.AgentModel = "fake/two" })
	waitTaskStatus(t, c.st, id, model.TaskReview)
	c.conversation(c.lastRun(id).ID, "Hello from ACP.",
		"Fake ACP runs without the MCP connections legacy, remote: it does not support their transport.",
		"Fake ACP does not let Delta Agent choose its model, so it does not run on fake/two")
	if got := c.opened("session/new"); got != acpFiles {
		t.Errorf("MCP servers = %s", got)
	}
	if got := c.models(); got != "" {
		t.Errorf("models set = %q", got)
	}
	if got := strings.Join(c.timeline(id, "connections.loaded"), ""); !strings.Contains(got, "Fake ACP has no http transport") {
		t.Errorf("connections.loaded = %s", got)
	}
}

// A model the agent does not take fails a new session.
func TestACPSessionModelRefused(t *testing.T) {
	for _, tt := range []struct{ model, want string }{
		{"fake/typo", "Fake ACP does not offer the model fake/typo. It offers fake/one, fake/broken"},
		{"fake/broken", "Fake ACP refused the model fake/broken"},
	} {
		t.Run(tt.model, func(t *testing.T) {
			t.Setenv(fakeacp.EnvModels, "fake/one,fake/broken")
			c := newACPTest(t)
			ctx := context.Background()
			const id = "tsk_acp_refused"
			task := model.Task{ID: id, Title: "refused", Prompt: "say hello", RepoPath: t.TempDir(), AgentKind: acpKind, AgentModel: tt.model, Status: model.TaskQueued}
			if err := c.st.CreateTask(ctx, task); err != nil {
				t.Fatal(err)
			}
			if _, err := c.o.StartTask(ctx, id); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("StartTask = %v, want %q", err, tt.want)
			}
			waitTaskStatus(t, c.st, id, model.TaskFailed)
			if got := c.acpPrompts(); len(got) != 0 {
				t.Fatalf("the agent got %v", got)
			}
		})
	}
}

// An agent that no longer has the model keeps the session, not the model.
func TestACPSessionModelGone(t *testing.T) {
	t.Setenv(fakeacp.EnvModels, "fake/one,fake/two")
	t.Setenv(fakeacp.EnvSessions, "*")
	c := newACPTest(t)
	const id = "tsk_acp_gone_model"
	go c.o.sweepLoop(t.Context())
	c.start(id, "run a command", func(task *model.Task) { task.AgentModel = "fake/two" })
	c.asked(id, "")
	first := c.lastRun(id)
	c.killACP(first)
	waitTaskStatus(t, c.st, id, model.TaskFailed)
	t.Setenv(fakeacp.EnvModels, "fake/one")
	if _, err := c.o.RetryTask(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, c.st, id, model.TaskReview)
	last := c.lastRun(id)
	if !last.Resumed || last.AgentSessionID != first.AgentSessionID {
		t.Fatalf("second run = %+v", last)
	}
	c.conversation(last.ID, "Fake ACP did not take the model fake/two: the session goes on with fake/one.")
}

// A model that went to the agent as a flag may have another name in the
// protocol, or none.
func TestACPSessionModelFlag(t *testing.T) {
	for _, models := range []string{"none", "fake/one,fake/two"} {
		t.Run(models, func(t *testing.T) {
			t.Setenv(fakeacp.EnvModels, models)
			c := newACPTest(t)
			c.o.Close()
			c.deps.Config.Agents.Custom[0].ModelFlag = "--model"
			c.serve()
			const id = "tsk_acp_flag"
			c.start(id, "say hello", func(task *model.Task) { task.AgentModel = "two" })
			waitTaskStatus(t, c.st, id, model.TaskReview)
			if said := c.conversation(c.lastRun(id).ID, "Hello from ACP."); strings.Contains(said, "does not let") {
				t.Errorf("conversation = %s", said)
			}
			if got := c.received(); !strings.Contains(got, `"--model`) || c.models() != "" {
				t.Errorf("the agent received:\n%s", got)
			}
		})
	}
}

// An agent that quotes what it got in an error gives no value away.
func TestACPSessionErrorIsMasked(t *testing.T) {
	t.Setenv(fakeacp.EnvMCP, "http")
	t.Setenv(fakeacp.EnvQuotes, "1")
	c := newACPTest(t)
	c.connections()
	ctx := context.Background()
	const id = "tsk_acp_quotes"
	task := model.Task{ID: id, Title: "quotes", Prompt: "say hello", RepoPath: t.TempDir(), AgentKind: acpKind, Status: model.TaskQueued}
	if err := c.st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	_, err := c.o.StartTask(ctx, id)
	if err == nil || !strings.Contains(err.Error(), "[connection files]") || strings.Contains(err.Error(), acpEnvSecret) || strings.Contains(err.Error(), acpHeaderSecret) {
		t.Errorf("StartTask = %v", err)
	}
	waitTaskStatus(t, c.st, id, model.TaskFailed)
	c.noSecret(id)
}

func TestACPSettings(t *testing.T) {
	c := newACPTest(t)
	c.connections()
	if m, e, err := c.o.normalizeAgentModelFor(acpKind, " fake/two ", ""); err != nil || m != "fake/two" || e != "" {
		t.Errorf("model = %q, %q, %v", m, e, err)
	}
	for _, bad := range [][2]string{{"", "high"}, {"claude-opus,newest", ""}} {
		if _, _, err := c.o.normalizeAgentModelFor(acpKind, bad[0], bad[1]); !errors.Is(err, ErrInvalid) {
			t.Errorf("model and effort %q = %v, want ErrInvalid", bad, err)
		}
	}
	if m, _, err := validateDefaultAgentModel(c.o.conf(), acpKind, "fake/two", ""); err != nil || m != "fake/two" {
		t.Errorf("default model = %q, %v", m, err)
	}
	a, _ := c.o.adapterFor(acpKind)
	if _, caps := a.Capabilities(c.o.tr); !contains(caps, "model") || contains(caps, "effort") {
		t.Errorf("capabilities = %v", caps)
	}
	menu, err := c.o.AgentModelsFor(t.Context(), AgentModelsQuery{Kind: acpKind})
	if err != nil || menu.Models == nil || len(menu.Models) != 0 || menu.Error != "" {
		t.Errorf("models = %+v, %v", menu, err)
	}
	in := c.o.subtaskInput(model.Task{ID: "tsk_parent", AgentKind: acpKind, AgentModel: "fake/two"}, subtasks.Proposal{Model: "another"}, "")
	if in.AgentModel == nil || *in.AgentModel != "fake/two" || !in.inheritedModel {
		t.Errorf("a subtask's model = %v, want its parent's", in.AgentModel)
	}
	section, err := c.o.connectionsSection(t.Context(), "", acpKind)
	if err != nil || !strings.Contains(section, "files") || !strings.Contains(section, "unless you do not support its transport") {
		t.Errorf("connections section = %s, %v", section, err)
	}
}

func TestACPOnRunner(t *testing.T) {
	t.Setenv(fakeacp.EnvMCP, "http")
	t.Setenv(fakeacp.EnvModels, "fake/one,fake/two")
	c := newACPTest(t)
	r := putOnRunner(t, c)
	r.connect()
	r.connections()
	const id = "tsk_acp_runner"
	r.start(id, "run a command", func(task *model.Task) { task.RunnerID, task.AgentModel = r.id, "fake/two" })
	run := r.lastRun(id)
	if got := r.opened("session/new"); got != acpFiles+","+acpRemote {
		t.Errorf("MCP servers = %s", got)
	}
	if got := r.models(); got != "fake/two" {
		t.Errorf("models set = %q", got)
	}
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
