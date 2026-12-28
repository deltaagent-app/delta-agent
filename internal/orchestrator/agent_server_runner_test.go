package orchestrator

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// serverLookRunner is a runner that answers the look at an agent's server
// from a fake /proc of its own, as the runner does with agentproc.
type serverLookRunner struct {
	mu    sync.Mutex
	tree  *fakeProcTree
	asked []runnerapi.AgentServerRequest
}

func (f *serverLookRunner) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != runnerapi.PathAgentServer {
		runnerapi.WriteError(w, http.StatusNotFound, "", "no such operation")
		return
	}
	var in runnerapi.AgentServerRequest
	if !runnerapi.Decode(w, r, &in) {
		return
	}
	f.mu.Lock()
	f.asked = append(f.asked, in)
	f.mu.Unlock()
	var info *herdr.ProcessInfo
	if in.Pane != nil {
		info = &herdr.ProcessInfo{ForegroundPGID: in.Pane.PGID}
		for _, p := range in.Pane.Processes {
			info.ForegroundProcesses = append(info.ForegroundProcesses, herdr.Process{PID: p.PID, Argv: p.Argv})
		}
	}
	l := agentproc.LookServer(f.tree.proc, f.tree.cgroot, in.AgentPID, in.AgentStart, info, filepath.Base(in.Binary), in.Cmd)
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.AgentServerResponse{
		AgentPID: l.Agent, AgentStart: l.AgentStart, NeedPane: l.NeedPane,
		ChildrenRead: l.ChildrenRead, ServerPID: l.Server, OOMKills: l.OOMKills,
	})
}

func (f *serverLookRunner) calls() []runnerapi.AgentServerRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]runnerapi.AgentServerRequest(nil), f.asked...)
}

// connectLookRunner connects runner id answering with api, announcing
// features.
func connectLookRunner(t *testing.T, o *Orchestrator, id string, api http.Handler, features ...string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	rc := &runnerConn{
		id:     id,
		hello:  tunnel.Hello{Features: features},
		facts:  &runnerapi.Facts{OS: "linux"},
		api:    runnerapi.Client{HTTP: &http.Client{Transport: handlerTransport{api}}},
		ctx:    ctx,
		cancel: cancel,
	}
	o.runnersMu.Lock()
	o.runnerConns[id] = rc
	o.runnersMu.Unlock()
	t.Cleanup(func() {
		cancel()
		o.runnersMu.Lock()
		delete(o.runnerConns, id)
		o.runnersMu.Unlock()
	})
}

// addRunnerOpenCodeRun makes a running OpenCode task on runner and returns
// the sweep's view of it.
func addRunnerOpenCodeRun(t *testing.T, o *Orchestrator, id, runner string) sweepRun {
	t.Helper()
	ctx := context.Background()
	createTestTask(t, o.st, id, model.TaskRunning)
	task, err := o.st.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	task.AgentKind, task.RunnerID = "opencode", runner
	now := time.Now().UTC()
	run := model.Run{
		ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: runnerSession(runner), AgentKind: "opencode",
		PaneID: runnerScoped(runner, "pane_1"), WorkspaceID: runnerScoped(runner, "ws_1"), RunnerID: runner,
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}
	if err := o.st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	o.active[id] = &activeRun{task: *task, run: run}
	o.mu.Unlock()
	return sweepRun{taskID: id, runID: run.ID, paneID: run.PaneID, workspaceID: run.WorkspaceID,
		taskStatus: model.TaskRunning, agentKind: "opencode", runnerID: runner}
}

func lastEvent(t *testing.T, o *Orchestrator, taskID, typ string) *model.TimelineEvent {
	t.Helper()
	evs, err := o.st.ListEvents(context.Background(), taskID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var found *model.TimelineEvent
	for i := range evs {
		if evs[i].Type == typ {
			found = &evs[i]
		}
	}
	return found
}

// An OpenCode run on a runner whose server is killed ends failed with
// agent_server_lost, as one here does: the runner reads its own processes,
// asked about the TUI it found while that runs, and this side keeps the
// timers and ends the run.
func TestWatchAgentServersOnARunner(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	tree, p := openCodeTree(t)
	// This machine has no such processes: only the runner's tree counts.
	setVar(t, &agentProcRoot, t.TempDir())
	o.serverProbe = p.probe()
	api := &serverLookRunner{tree: tree}
	const runner = "rnr_oc"
	connectLookRunner(t, o, runner, api, runnerapi.FeatureUpkeep)
	runs := []sweepRun{addRunnerOpenCodeRun(t, o, "tsk_roc", runner)}

	t0 := time.Now()
	o.watchAgentServers(ctx, runs, t0)
	if w := o.serverWatches["tsk_roc"]; w == nil || w.agentPID != 100 || w.serverPID != 101 {
		t.Fatalf("healthy run: watch %+v", w)
	}
	tree.kill(101, 100)
	tree.oomKills(2)
	o.watchAgentServers(ctx, runs, t0.Add(sweepInterval))
	if view, err := o.GetTask(ctx, "tsk_roc"); err != nil || view.Status != model.TaskRunning {
		t.Fatalf("after one pass without the server: %v %v", view.Status, err)
	}
	o.watchAgentServers(ctx, runs, t0.Add(sweepInterval+agentServerLostAfter))

	view, err := o.GetTask(ctx, "tsk_roc")
	if err != nil {
		t.Fatal(err)
	}
	if view.Status != model.TaskFailed || !strings.HasPrefix(view.Error, "agent_server_lost: opencode serve (pid 101) is gone") ||
		!strings.Contains(view.Error, "2 OOM kills") {
		t.Fatalf("task = %s %q, want failed with agent_server_lost", view.Status, view.Error)
	}
	ev := lastEvent(t, o, "tsk_roc", "agent.server_lost")
	if ev == nil || ev.Payload["evidence"] != "process" || fmt.Sprint(ev.Payload["server_pid"]) != "101" ||
		fmt.Sprint(ev.Payload["oom_kills"]) != "2" {
		t.Fatalf("agent.server_lost = %+v", ev)
	}
	// The pane's processes were asked for once; the runner was asked about
	// the TUI it found after that, without them.
	if p.infoCalls != 1 {
		t.Errorf("pane.process_info calls = %d, want 1", p.infoCalls)
	}
	calls := api.calls()
	if len(calls) != 4 || calls[0].Pane != nil || calls[1].Pane == nil || calls[2].Pane != nil || calls[2].AgentPID != 100 ||
		calls[0].Cmd != "serve" || calls[0].Binary != "opencode" {
		t.Errorf("runner asked %+v", calls)
	}
}

// A runner of an older build reads nothing: the screen alone decides, as
// for a run whose server was never seen.
func TestWatchAgentServersOnAnOlderRunner(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	tree, p := openCodeTree(t)
	o.serverProbe = p.probe()
	api := &serverLookRunner{tree: tree}
	const runner = "rnr_old"
	connectLookRunner(t, o, runner, api)
	runs := []sweepRun{addRunnerOpenCodeRun(t, o, "tsk_old", runner)}

	t0 := time.Now()
	o.watchAgentServers(ctx, runs, t0)
	p.mu.Lock()
	p.screen = screenLost
	p.mu.Unlock()
	o.watchAgentServers(ctx, runs, t0.Add(sweepInterval))
	o.watchAgentServers(ctx, runs, t0.Add(sweepInterval+agentServerScreenLostAfter))
	view, err := o.GetTask(ctx, "tsk_old")
	if err != nil {
		t.Fatal(err)
	}
	if view.Status != model.TaskFailed || !strings.Contains(view.Error, `OpenCode has shown "Connection lost"`) {
		t.Fatalf("task = %s %q, want failed by the screen", view.Status, view.Error)
	}
	if ev := lastEvent(t, o, "tsk_old", "agent.server_lost"); ev == nil || ev.Payload["evidence"] != "screen" {
		t.Fatalf("agent.server_lost = %+v", ev)
	}
	if n := len(api.calls()); n != 0 || p.infoCalls != 0 {
		t.Errorf("an older runner was asked %d times, the pane %d times", n, p.infoCalls)
	}
}
