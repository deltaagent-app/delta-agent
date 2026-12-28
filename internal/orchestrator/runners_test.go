package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

func TestRunnerScopedIDs(t *testing.T) {
	cases := []struct{ runner, id, scoped string }{
		{"", "w1:p1", "w1:p1"},
		{"rnr_ab", "w1:p1", "rnr_ab/w1:p1"},
		{"rnr_ab", "", ""},
		{"rnr_ab", "fix-login-4e2v", "rnr_ab/fix-login-4e2v"},
	}
	for _, c := range cases {
		if got := runnerScoped(c.runner, c.id); got != c.scoped {
			t.Fatalf("runnerScoped(%q, %q) = %q, want %q", c.runner, c.id, got, c.scoped)
		}
		if c.id == "" {
			continue
		}
		r, local := splitRunnerScoped(c.scoped)
		if r != c.runner || local != c.id {
			t.Fatalf("splitRunnerScoped(%q) = %q, %q; want %q, %q", c.scoped, r, local, c.runner, c.id)
		}
	}
	// This machine's ids never look like a runner's, whatever they hold.
	for _, id := range []string{"w1/p1", "rnr_ab", "rnr_ab/", "agent/x"} {
		if r, local := splitRunnerScoped(id); r != "" || local != id {
			t.Fatalf("splitRunnerScoped(%q) = %q, %q; want this machine", id, r, local)
		}
	}
}

func TestSlotKeys(t *testing.T) {
	for _, c := range []struct{ runner, repo string }{{"", "/repo"}, {"rnr_ab", "/repo"}, {"rnr_ab", ""}} {
		r, repo := splitSlotKey(slotKey(c.runner, c.repo))
		if r != c.runner || repo != c.repo {
			t.Fatalf("slot key of %q %q came back as %q %q", c.runner, c.repo, r, repo)
		}
	}
	if slotKey("", "/repo") == slotKey("rnr_ab", "/repo") {
		t.Fatal("the same folder on two machines shares a slot key")
	}
}

// connectFakeRunner marks a runner connected for code that only asks
// whether it is (the queue), without a tunnel behind it.
func connectFakeRunner(t *testing.T, o *Orchestrator, id string) {
	t.Helper()
	o.runnersMu.Lock()
	o.runnerConns[id] = &runnerConn{id: id}
	o.runnersMu.Unlock()
	t.Cleanup(func() {
		o.runnersMu.Lock()
		delete(o.runnerConns, id)
		o.runnersMu.Unlock()
	})
}

func createRunnerTask(t *testing.T, st *store.Store, id, runnerID, repo string, status model.TaskStatus, created time.Time) {
	t.Helper()
	if err := st.CreateTask(context.Background(), model.Task{
		ID: id, Title: id, Prompt: "do " + id, RepoPath: repo, AgentKind: "claude",
		Status: status, AutoStart: true, RunnerID: runnerID, CreatedAt: created, UpdatedAt: created,
	}); err != nil {
		t.Fatalf("CreateTask %s: %v", id, err)
	}
}

// Each machine has its own slots: a full server does not hold a runner's
// task, a runner's own limit holds its second task, and a task whose runner
// is away waits without taking anyone's slot.
func TestQueueCountsEachMachine(t *testing.T) {
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 1
		c.Queue.MaxPerRepo = 4
	})
	ctx := context.Background()
	near, err := st.CreateRunner(ctx, store.RunnerRecord{Name: "near", TokenSHA256: "a", MaxConcurrent: 1})
	if err != nil {
		t.Fatal(err)
	}
	away, err := st.CreateRunner(ctx, store.RunnerRecord{Name: "away", TokenSHA256: "b"})
	if err != nil {
		t.Fatal(err)
	}
	connectFakeRunner(t, o, near.ID)

	repo := "/srv/repo"
	base := time.Now().UTC()
	// This server's one slot is taken.
	createRunnerTask(t, st, "tsk_busy", "", repo, model.TaskRunning, base)
	mustCreateRunRow(t, st, "run_busy", "tsk_busy", "")
	createRunnerTask(t, st, "tsk_local", "", repo, model.TaskQueued, base.Add(time.Second))
	createRunnerTask(t, st, "tsk_near1", near.ID, repo, model.TaskQueued, base.Add(2*time.Second))
	createRunnerTask(t, st, "tsk_near2", near.ID, repo, model.TaskQueued, base.Add(3*time.Second))
	createRunnerTask(t, st, "tsk_away", away.ID, repo, model.TaskQueued, base.Add(4*time.Second))

	queued, err := st.QueuedTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	admitted, stale, err := o.admitQueued(ctx, o.currentQueueEpoch(), queued, nil, nil, nil)
	if err != nil || stale {
		t.Fatalf("admitQueued: %v (stale=%v)", err, stale)
	}
	if len(admitted) != 1 || admitted[0].ID != "tsk_near1" {
		ids := make([]string, 0, len(admitted))
		for _, a := range admitted {
			ids = append(ids, a.ID)
		}
		t.Fatalf("admitted %v, want only tsk_near1", ids)
	}
	o.mu.Lock()
	key := o.admitted["tsk_near1"]
	delete(o.admitted, "tsk_near1")
	o.mu.Unlock()
	if key != slotKey(near.ID, repo) {
		t.Fatalf("reservation key = %q, want the runner's", key)
	}
	// This server's slot count still sees only its own run.
	if n := slotsInUse(t, o); n != 1 {
		t.Fatalf("this server's slots in use = %d, want 1", n)
	}
}

// mustCreateRunRow writes a live run for a task on runnerID.
func mustCreateRunRow(t *testing.T, st *store.Store, id, taskID, runnerID string) {
	t.Helper()
	now := time.Now().UTC()
	session := "test"
	if runnerID != "" {
		session = runnerSession(runnerID)
	}
	if err := st.CreateRun(context.Background(), model.Run{
		ID: id, TaskID: taskID, Attempt: 1, HerdrSession: session, RunnerID: runnerID,
		PaneID: runnerScoped(runnerID, "w1:p1"), AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatalf("CreateRun %s: %v", id, err)
	}
}

func TestRunnerTokens(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	ctx := context.Background()

	created, err := o.CreateRunner(ctx, RunnerInput{Name: strp("box")})
	if err != nil {
		t.Fatal(err)
	}
	if !IsRunnerToken(created.Token) || len(created.Token) < 40 {
		t.Fatalf("token = %q", created.Token)
	}
	if strings.Contains(created.Command, created.Token) || !strings.Contains(created.Command, "DELTA_AGENT_RUNNER_TOKEN=<token> delta-agent runner") {
		t.Fatalf("command = %q: the token must not be in it", created.Command)
	}
	if _, err := o.CreateRunner(ctx, RunnerInput{Name: strp("box")}); err == nil {
		t.Fatal("a second runner named box was created")
	}

	id, ok, err := o.AuthenticateRunner(ctx, created.Token)
	if err != nil || !ok || id != created.Runner.ID {
		t.Fatalf("AuthenticateRunner(token) = %q, %v, %v", id, ok, err)
	}
	for _, bad := range []string{"", RunnerTokenPrefix, created.Token + "x", "bad_" + created.Token[4:], strings.TrimPrefix(created.Token, RunnerTokenPrefix)} {
		if _, ok, err := o.AuthenticateRunner(ctx, bad); ok || err != nil {
			t.Fatalf("AuthenticateRunner(%q) = %v, %v; want refused", bad, ok, err)
		}
	}

	rotated, err := o.RotateRunnerToken(ctx, created.Runner.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := o.AuthenticateRunner(ctx, created.Token); ok {
		t.Fatal("the old token still opens the runner after rotation")
	}
	if id, ok, _ := o.AuthenticateRunner(ctx, rotated.Token); !ok || id != created.Runner.ID {
		t.Fatal("the new token does not open the runner")
	}

	if _, err := o.UpdateRunner(ctx, created.Runner.ID, RunnerInput{MaxConcurrent: intp(-1)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("negative limit: err = %v, want ErrInvalid", err)
	}
	if err := o.DeleteRunner(ctx, created.Runner.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := o.AuthenticateRunner(ctx, rotated.Token); ok {
		t.Fatal("a deleted runner's token still opens it")
	}
}

func TestRunnerRunsAreOnTheirOwnRuntime(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	runner := model.Run{RunnerID: "rnr_ab", HerdrSession: runnerSession("rnr_ab")}
	if !o.runOnCurrentRuntime(runner) {
		t.Fatal("a runner run is not on its runner's runtime")
	}
	if o.runOnCurrentRuntime(model.Run{RunnerID: "rnr_ab", HerdrSession: "test"}) {
		t.Fatal("a runner run recorded under this server's session counts as its runner's")
	}
	if !o.runOnCurrentRuntime(model.Run{HerdrSession: "test"}) {
		t.Fatal("this server's run is not on its runtime")
	}
}

// The router sends an offline runner's call nowhere: RunnerOfflineError,
// a conflict, never this machine's runtime.
func TestRouterRefusesOfflineRunner(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	rec, err := st.CreateRunner(context.Background(), store.RunnerRecord{Name: "gone", TokenSHA256: "x"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = o.client().AgentGet(context.Background(), runnerScoped(rec.ID, "w1:p1"))
	var offline *RunnerOfflineError
	if !errors.As(err, &offline) || offline.RunnerID != rec.ID || !errors.Is(err, ErrConflict) {
		t.Fatalf("AgentGet on an offline runner: err = %v", err)
	}
	if !strings.Contains(err.Error(), "gone") {
		t.Fatalf("the error does not name the runner: %v", err)
	}
}
