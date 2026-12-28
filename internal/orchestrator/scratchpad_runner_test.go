//go:build unix

package orchestrator

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/runnersys"
	"deltaagent.app/delta-agent/internal/scratchpad"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// scratchpadRunner is a runner whose own tree holds no scratchpad and whose
// agent user's tree holds one; its machine operations are runnersys's, but
// for the agent user's account, sudo and the ACL commands, which it records.
type scratchpadRunner struct {
	mu     sync.Mutex
	asked  []runnerapi.ScratchpadCleanRequest
	execs  []string
	ownHit bool
}

func (f *scratchpadRunner) handler(t *testing.T, m *runnersys.Machine) http.Handler {
	inner := http.NewServeMux()
	m.Routes(inner)
	mux := http.NewServeMux()
	mux.Handle("/", inner)
	mux.HandleFunc("POST "+runnerapi.PathSysUser, func(w http.ResponseWriter, r *http.Request) {
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.UserResponse{UID: "4242", GID: "4242", Home: "/home/platform-agent"})
	})
	mux.HandleFunc("POST "+runnerapi.PathSysLookPath, func(w http.ResponseWriter, r *http.Request) {
		var in runnerapi.LookPathRequest
		if !runnerapi.Decode(w, r, &in) {
			return
		}
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.LookPathResponse{Path: "/usr/bin/" + in.Name})
	})
	mux.HandleFunc("POST "+runnerapi.PathSysExec, func(w http.ResponseWriter, r *http.Request) {
		var in runnerapi.ExecRequest
		if !runnerapi.Decode(w, r, &in) {
			return
		}
		f.mu.Lock()
		f.execs = append(f.execs, strings.Join(in.Argv, " "))
		f.mu.Unlock()
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ExecResponse{})
	})
	mux.HandleFunc("POST "+runnerapi.PathScratchpadClean, func(w http.ResponseWriter, r *http.Request) {
		var in runnerapi.ScratchpadCleanRequest
		if !runnerapi.Decode(w, r, &in) {
			return
		}
		f.mu.Lock()
		f.asked = append(f.asked, in)
		own := f.ownHit
		f.mu.Unlock()
		switch {
		case in.Agent == nil && own:
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ScratchpadCleanResponse{Status: "cleaned", Path: "/tmp/claude-1000/x/" + in.SessionID, BytesFreed: 30})
		case in.Agent == nil:
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ScratchpadCleanResponse{Status: "missing", Path: "/tmp/claude-1000/x/" + in.SessionID})
		default:
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ScratchpadCleanResponse{
				Status: "cleaned", Path: fmt.Sprintf("/tmp/claude-%d/x/%s", in.Agent.UID, in.SessionID), BytesFreed: 70,
			})
		}
	})
	return mux
}

// connectScratchpadRunner connects runner id with f's operations and its
// binary at exe; features are its hello's.
func connectScratchpadRunner(t *testing.T, o *Orchestrator, id string, f *scratchpadRunner, exe string, features ...string) {
	t.Helper()
	m := &runnersys.Machine{DataDir: t.TempDir(), Home: t.TempDir(), Executable: exe}
	facts := m.Facts()
	rc := &runnerConn{
		id:    id,
		hello: tunnel.Hello{Features: append([]string{runnerapi.FeatureMachine}, features...)},
		facts: &facts,
		api:   runnerapi.Client{HTTP: &http.Client{Transport: handlerTransport{f.handler(t, m)}}},
		ctx:   context.Background(),
	}
	o.runnersMu.Lock()
	o.runnerConns[id] = rc
	o.runnersMu.Unlock()
	t.Cleanup(func() {
		o.runnersMu.Lock()
		delete(o.runnerConns, id)
		o.runnersMu.Unlock()
	})
}

func scratchpadEvents(t *testing.T, o *Orchestrator, taskID string) []model.TimelineEvent {
	t.Helper()
	evs, err := o.st.ListEvents(context.Background(), taskID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []model.TimelineEvent
	for _, e := range evs {
		if e.Type == eventScratchpadCleanup {
			out = append(out, e)
		}
	}
	return out
}

// A finished task's Claude scratchpads on a runner are cleaned there:
// the runner's own tree, then the agent user's through the
// runner's binary, which the account is granted traverse on first; a
// runner that is away keeps them and says so, and one of an older build
// is a silent no-op. This machine's cleaner is never asked.
func TestRunnerScratchpadCleanup(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	ctx := context.Background()
	o.scratchpadClean = func(context.Context, scratchpad.Request) (scratchpad.Result, error) {
		t.Fatal("a runner's scratchpad was cleaned on this machine")
		return scratchpad.Result{}, nil
	}
	repo := t.TempDir()
	project := createTestProject(t, o, "Atlas", repo)
	task := seedScratchpadTask(t, o, project, model.TaskDone)
	started := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	runOn := func(n int, runner, session, worktree string) model.Run {
		return model.Run{
			ID: fmt.Sprintf("run_%d", n), TaskID: task.ID, Attempt: n, RunnerID: runner, AgentKind: "claude",
			AgentSessionID: session, WorktreePath: worktree, Status: model.RunEnded, StartedAt: started.Add(time.Duration(n) * time.Minute),
		}
	}
	const (
		sessionOwn   = "3054167c-1cd9-4aac-88e3-427fc1e6255f"
		sessionAgent = "70c91dbb-7780-4601-8e31-4854000b6daa"
		sessionAway  = "8d7e2f10-5b4c-4a3e-9f21-0c6b7a8d9e10"
		sessionOld   = "a1b2c3d4-e5f6-4a7b-8c9d-0e1f2a3b4c5d"
	)

	exeDir := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(exeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	near := &scratchpadRunner{ownHit: true}
	connectScratchpadRunner(t, o, "rnr_near", near, filepath.Join(exeDir, "platform"), runnerapi.FeatureUpkeep)
	old := &scratchpadRunner{}
	connectScratchpadRunner(t, o, "rnr_old", old, "")

	runs := []model.Run{
		runOn(1, "rnr_near", sessionOwn, "/runner/worktrees/w1"),
		runOn(2, "rnr_away", sessionAway, ""),
		runOn(3, "rnr_old", sessionOld, ""),
	}
	if audited, freed := o.cleanupClaudeScratchpads(ctx, task, runs, "done", task.ID); !audited || freed != 30 {
		t.Fatalf("audited %v, freed %d", audited, freed)
	}
	if len(near.asked) != 1 || near.asked[0] != (runnerapi.ScratchpadCleanRequest{
		Workdir: "/runner/worktrees/w1", RepoPath: repo, SessionID: sessionOwn, FirstRunAt: runs[0].StartedAt,
	}) {
		t.Fatalf("runner asked %+v", near.asked)
	}
	if len(old.asked) != 0 {
		t.Fatalf("an older runner was asked %+v", old.asked)
	}
	evs := scratchpadEvents(t, o, task.ID)
	byRun := map[string]model.TimelineEvent{}
	for _, e := range evs {
		byRun[e.RunID] = e
	}
	if len(evs) != 2 {
		t.Fatalf("events = %+v, want the cleaned and the away one", evs)
	}
	if e := byRun["run_1"]; e.Payload["status"] != "cleaned" || e.Payload["runner"] != "rnr_near" || fmt.Sprint(e.Payload["bytes_freed"]) != "30" {
		t.Errorf("cleaned event = %+v", e.Payload)
	}
	if e := byRun["run_2"]; e.Payload["status"] != "error" || !strings.Contains(fmt.Sprint(e.Payload["error"]), "not connected") {
		t.Errorf("away event = %+v", e.Payload)
	}

	// With an agent user, a scratchpad that is not in the runner's own
	// tree is cleaned in the account's, through the runner's binary.
	cfg := *o.conf()
	cfg.AgentUser = config.AgentUserConfig{Name: "platform-agent", HomeView: filepath.Join(t.TempDir(), "agent-home")}
	o.cfg.Store(&cfg)
	near.mu.Lock()
	near.ownHit, near.asked = false, nil
	near.mu.Unlock()
	if _, freed := o.cleanupClaudeScratchpads(ctx, task, []model.Run{runOn(4, "rnr_near", sessionAgent, "")}, "done", task.ID); freed != 70 {
		t.Fatalf("freed %d in the agent's tree", freed)
	}
	if len(near.asked) != 2 || near.asked[0].Agent != nil ||
		near.asked[1].Agent == nil || *near.asked[1].Agent != (runnerapi.ScratchpadAgent{Name: "platform-agent", UID: 4242, Sudo: "/usr/bin/sudo"}) ||
		near.asked[1].Workdir != repo {
		t.Fatalf("runner asked %+v", near.asked)
	}
	granted := false
	for _, c := range near.execs {
		if strings.HasPrefix(c, "setfacl -m u:platform-agent:--x") && strings.HasSuffix(c, exeDir) {
			granted = true
		}
	}
	if !granted {
		t.Fatalf("no traverse grant on the runner's binary folder: %q", near.execs)
	}
}
