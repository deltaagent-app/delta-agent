//go:build unix

package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentbridge"
	"deltaagent.app/delta-agent/internal/agentbridge/fakecodex"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runner"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/transcript"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// codexRunnerTest is codexTest with the agent on a runner: a real one, over
// a real tunnel, whose terminal runtime is the fake herdr with the pane.
type codexRunnerTest struct {
	*codexTest
	id      string
	dataDir string
	handler http.Handler
	// disconnect drops the runner's connection, as a network does.
	disconnect func()
}

func newCodexRunnerTest(t *testing.T) *codexRunnerTest {
	t.Helper()
	return putOnRunner(t, newCodexTest(t))
}

// putOnRunner puts the agents of base on a runner.
func putOnRunner(t *testing.T, base *codexTest) *codexRunnerTest {
	t.Helper()
	c := &codexRunnerTest{codexTest: base}
	c.o.Close()
	c.local = newResumeFakeHerdr(t, false)
	c.serve()
	dir, err := os.MkdirTemp("", "cxr")
	if err != nil {
		t.Fatal(err)
	}
	c.dataDir = dir
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	name := "box"
	made, err := c.o.CreateRunner(context.Background(), RunnerInput{Name: &name})
	if err != nil {
		t.Fatal(err)
	}
	c.id = made.Runner.ID
	r, err := runner.New(runner.Options{
		ServerURL: "http://127.0.0.1:1", Token: "plr_test", Name: name, DataDir: dir,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	own := withoutEngine(r.Handler())
	c.handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != runnerapi.PathHerdr {
			own.ServeHTTP(w, req)
			return
		}
		tunnel.ServeStream(w, req, func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", c.fake.socket)
		})
	})
	t.Cleanup(func() {
		if c.disconnect != nil {
			c.disconnect()
		}
	})
	return c
}

// connect connects the runner, again after a disconnect.
func (c *codexRunnerTest) connect() {
	c.t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		c.t.Fatal(err)
	}
	defer ln.Close()
	server, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		c.t.Fatal(err)
	}
	conn, err := ln.Accept()
	if err != nil {
		c.t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = tunnel.Serve(ctx, conn, c.handler)
	}()
	o := c.o
	if err := o.ConnectRunner(c.id, tunnel.Hello{}, server); err != nil {
		stop()
		c.t.Fatalf("ConnectRunner: %v", err)
	}
	c.disconnect = func() {
		c.disconnect = nil
		stop()
		_ = conn.Close()
		<-served
		c.until("the runner's leave", func() bool { return o.runnerConn(c.id) == nil })
	}
}

func (c *codexRunnerTest) startThere(id, text string) model.Run {
	c.t.Helper()
	c.start(id, text, func(task *model.Task) { task.RunnerID = c.id })
	return c.lastRun(id)
}

func (c *codexRunnerTest) status(id string) model.TaskStatus {
	c.t.Helper()
	task, err := c.st.GetTask(context.Background(), id)
	if err != nil || task == nil {
		c.t.Fatalf("GetTask: %v, %v", task, err)
	}
	return task.Status
}

func (c *codexRunnerTest) bridgeFiles() []string {
	entries, _ := os.ReadDir(filepath.Join(c.dataDir, agentbridge.Dir))
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestCodexOnRunner(t *testing.T) {
	c := newCodexRunnerTest(t)
	c.connect()
	ctx := context.Background()
	const id = "tsk_cxr_start"
	run := c.startThere(id, "run a command")
	if run.Transport != model.TransportAppServer || run.RunnerID != c.id {
		t.Fatalf("run = transport %q on runner %q", run.Transport, run.RunnerID)
	}
	files := agentbridge.FilesOf(c.dataDir, run.ID)
	if info, err := os.Stat(files.Spec); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("spec on the runner: %v, %v", info, err)
	}
	if left := bridgeLeftovers(ctx, c.o.localHost()); len(left) > 0 {
		t.Fatalf("files of the bridge on the server: %v", left)
	}
	d := c.asked(id, "")
	c.choose(id, d, 0, "")
	waitTaskStatus(t, c.st, id, model.TaskReview)
	if got := c.received(); !strings.Contains(got, `"result":{"decision":"accept"}`) {
		t.Fatalf("answer missing in:\n%s", got)
	}

	if _, err := c.o.SendMessage(ctx, id, "work for long", nil, nil); err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, c.st, id, model.TaskRunning)
	c.until("interrupt", func() bool {
		if err := c.o.SendKeys(ctx, id, []string{"esc"}); err != nil {
			t.Fatalf("Esc: %v", err)
		}
		return len(c.calls("turn/interrupt")) > 0
	})
	waitTaskStatus(t, c.st, id, model.TaskReview)

	if _, err := c.o.StopTask(ctx, id); err != nil {
		t.Fatal(err)
	}
	c.until("removal of the bridge's files", func() bool {
		left := c.bridgeFiles()
		return !slices.Contains(left, filepath.Base(files.Spec)) && !slices.Contains(left, filepath.Base(files.Socket))
	})
	t.Setenv(fakecodex.EnvRollouts, fakecodex.ThreadID)
	if _, err := c.o.RetryTask(ctx, id); err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, c.st, id, model.TaskReview)
	if resumed := c.calls("thread/resume"); len(resumed) != 1 || !c.lastRun(id).Resumed {
		t.Fatalf("thread/resume = %v, run %+v", resumed, c.lastRun(id))
	}
	c.noScreen()
}

func TestCodexOnRunnerSurvivesRestart(t *testing.T) {
	c := newCodexRunnerTest(t)
	c.connect()
	const id = "tsk_cxr_restart"
	run := c.startThere(id, "ask a question")
	first := c.asked(id, "")
	c.choose(id, first, 0, "")
	second := c.asked(id, first.ID)

	stale := filepath.Join(c.dataDir, agentbridge.Dir, "run_old.json")
	if err := os.WriteFile(stale, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c.o.Close()
	c.disconnect()
	c.serve()
	if err := c.o.StartReconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	c.connect()
	again := c.asked(id, "")
	if again.ID != second.ID {
		t.Fatalf("dialog after the restart = %+v, want %+v", again, second)
	}
	c.choose(id, again, 0, "")
	waitTaskStatus(t, c.st, id, model.TaskReview)
	if got := c.lastRun(id); got.ID != run.ID || len(c.calls("thread/start")) != 1 {
		t.Fatalf("the restart started another run or conversation: %+v", got)
	}
	if left := c.bridgeFiles(); slices.Contains(left, "run_old.json") || !slices.Contains(left, run.ID+".sock") {
		t.Fatalf("files on the runner = %v; want those of %s only", left, run.ID)
	}
	c.noScreen()
}

// Losing the runner says nothing about its agent: the task stays where it is,
// and goes on once the runner is back.
func TestCodexOnRunnerSurvivesLostConnection(t *testing.T) {
	c := newCodexRunnerTest(t)
	c.connect()
	ctx := context.Background()
	const id = "tsk_cxr_lost"
	run := c.startThere(id, "run a command")
	d := c.asked(id, "")
	session := c.o.bridgeSession(run.PaneID)

	c.disconnect()
	c.until("lost connection", func() bool { return session.away() != nil })
	c.o.sweep(ctx)
	if got := c.status(id); got != model.TaskNeedsInput {
		t.Fatalf("status without the runner = %s", got)
	}
	option := 0
	err := c.o.AnswerDialog(ctx, id, DialogAnswer{DialogID: d.ID, Option: &option})
	var offline *RunnerOfflineError
	if !errors.As(err, &offline) {
		t.Fatalf("answer without the runner: %v", err)
	}

	c.connect()
	c.until("the session's return", func() bool { return session.away() == nil })
	c.choose(id, c.asked(id, ""), 0, "")
	waitTaskStatus(t, c.st, id, model.TaskReview)

	// A turn that ends meanwhile is seen afterwards.
	if _, err := c.o.SendMessage(ctx, id, "work for long", nil, nil); err != nil {
		t.Fatal(err)
	}
	waitTaskStatus(t, c.st, id, model.TaskRunning)
	c.disconnect()
	other, err := agentbridge.Dial(ctx, agentbridge.FilesOf(c.dataDir, run.ID).Socket)
	if err != nil {
		t.Fatal(err)
	}
	st := other.State()
	if err := other.Call(ctx, "turn/interrupt", map[string]any{"threadId": st.Thread, "turnId": st.Turn}, nil); err != nil {
		t.Fatal(err)
	}
	other.Close()
	c.o.sweep(ctx)
	if got := c.status(id); got != model.TaskRunning {
		t.Fatalf("status without the runner = %s", got)
	}
	c.connect()
	waitTaskStatus(t, c.st, id, model.TaskReview)
	if got := c.lastRun(id); got.ID != run.ID || got.EndedAt != nil || len(c.calls("thread/start")) != 1 {
		t.Fatalf("the lost connection ended the run: %+v", got)
	}
	c.noScreen()
}

// A message whose confirmation the connection took along is not sent twice,
// and not reported as lost.
func TestCodexOnRunnerMessageCutOff(t *testing.T) {
	c := newCodexRunnerTest(t)
	c.connect()
	ctx := context.Background()
	const id = "tsk_cxr_cut"
	run := c.startThere(id, "say hello")
	waitTaskStatus(t, c.st, id, model.TaskReview)

	// The bridge holds still, so the message waits in its socket.
	c.mu.Lock()
	bridge := c.pane.Process.Pid
	c.mu.Unlock()
	if err := syscall.Kill(-bridge, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	sent := make(chan error, 1)
	go func() { sent <- bridgeRoute{c.o}.send(ctx, run.PaneID, "say it again") }()
	time.Sleep(200 * time.Millisecond)
	c.disconnect()
	if err := syscall.Kill(-bridge, syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	c.until("the message", func() bool { return len(c.calls("turn/start")) == 2 })
	select {
	case err := <-sent:
		t.Fatalf("send ended without the runner: %v", err)
	default:
	}
	c.connect()
	select {
	case err := <-sent:
		if err != nil {
			t.Fatalf("send: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("send did not end")
	}
	if n := len(c.calls("turn/start")); n != 2 {
		t.Fatalf("%d turns started, want 2", n)
	}
}

func TestCodexOnRunnerAgentGone(t *testing.T) {
	for name, restart := range map[string]bool{"attached": false, "after a restart": true} {
		t.Run(name, func(t *testing.T) {
			c := newCodexRunnerTest(t)
			go c.o.sweepLoop(t.Context())
			c.connect()
			const id = "tsk_cxr_gone"
			c.startThere(id, "work for long")
			waitTaskStatus(t, c.st, id, model.TaskRunning)
			if restart {
				c.o.Close()
			}
			c.disconnect()
			c.closePane()
			if restart {
				c.serve()
			}
			c.connect()
			waitTaskStatus(t, c.st, id, model.TaskFailed)
			// The run is stored right after its task.
			c.until("the run's end", func() bool { return c.lastRun(id).EndedAt != nil })
		})
	}
}

// A bridge that could not be reached says nothing about its agent: the run and
// the files that lead to it stay.
func TestCodexOnRunnerUnreached(t *testing.T) {
	c := newCodexRunnerTest(t)
	c.connect()
	const id = "tsk_cxr_unreached"
	run := c.startThere(id, "work for long")
	waitTaskStatus(t, c.st, id, model.TaskRunning)
	c.o.Close()
	c.disconnect()
	c.serve()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := c.o.attachBridgeSession(ctx, run); !errors.Is(err, errBridgeUnreached) {
		t.Fatalf("attach: %v, want %v", err, errBridgeUnreached)
	}
	if files := c.bridgeFiles(); len(files) != 2 {
		t.Fatalf("files on the runner = %q, want the start file and the socket", files)
	}
	c.connect()
	c.until("the session's return", func() bool {
		_, err := c.o.routeOf(model.TransportAppServer).status(context.Background(), run.PaneID)
		return err == nil
	})
	if got := c.status(id); got != model.TaskRunning {
		t.Fatalf("task status = %s, want running", got)
	}
}

// A runner of an older build keeps the terminal app and says so.
func TestCodexOnOlderRunner(t *testing.T) {
	c := newCodexRunnerTest(t)
	current := c.handler
	c.handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != runnerapi.PathInfo {
			current.ServeHTTP(w, req)
			return
		}
		rec := httptest.NewRecorder()
		current.ServeHTTP(rec, req)
		var info runnerapi.Info
		if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
			t.Error(err)
		}
		info.Features = slices.DeleteFunc(info.Features, func(f string) bool { return f == runnerapi.FeatureCodexBridge })
		runnerapi.WriteJSON(w, http.StatusOK, info)
	})
	c.connect()
	const id = "tsk_cxr_old"
	run := c.startThere(id, "say hello")
	if run.Transport != "" || len(c.calls("thread/start")) != 0 {
		t.Fatalf("run = transport %q; Codex received:\n%s", run.Transport, c.received())
	}
	msgs, _, err := c.st.ListMessages(context.Background(), run.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(msgs, func(m model.Message) bool { return strings.Contains(m.Content, "too old to drive it") }) {
		t.Fatalf("no word about the terminal app in %+v", msgs)
	}
}

// Isolation that cannot be had fails the start on a runner too: no bridge is
// started around it.
func TestCodexOnRunnerIsolationFailsClosed(t *testing.T) {
	c := newCodexRunnerTest(t)
	bin := t.TempDir()
	for _, engine := range []string{"podman", "docker"} {
		if err := os.WriteFile(filepath.Join(bin, engine), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	cfg := *c.o.cfg.Load()
	cfg.Container.Enabled = true
	c.o.cfg.Store(&cfg)
	c.connect()
	const id = "tsk_cxr_closed"
	if err := c.st.CreateTask(context.Background(), model.Task{
		ID: id, Title: id, Prompt: "say hello", RepoPath: t.TempDir(), RunnerID: c.id,
		AgentKind: transcript.AgentCodex, Status: model.TaskQueued,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.o.StartTask(context.Background(), id); err == nil {
		t.Fatal("the task started without its container")
	}
	waitTaskStatus(t, c.st, id, model.TaskFailed)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pane != nil || c.received() != "" {
		t.Fatalf("Codex was started; it received:\n%s", c.received())
	}
}
