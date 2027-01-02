package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/projectfs"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// fakeRunnerAPI answers the runner operations placing a pooled task asks:
// whether a folder is there (and a git checkout), and the runner's plan
// usage.
type fakeRunnerAPI struct {
	mu            sync.Mutex
	folders       map[string]bool // folder -> git checkout
	usage         limits.Snapshot
	limitReads    int
	limitReq      runnerapi.LimitsRequest
	limitBody     string // as it was sent
	pressure      runnerapi.PressureResponse
	pressureReads int
	listed        []string // the roots the files pane listed
}

func (f *fakeRunnerAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case runnerapi.PathPressure:
		f.mu.Lock()
		f.pressureReads++
		p := f.pressure
		f.mu.Unlock()
		runnerapi.WriteJSON(w, http.StatusOK, p)
	case runnerapi.PathPathExists:
		var in runnerapi.PathRequest
		if !runnerapi.Decode(w, r, &in) {
			return
		}
		f.mu.Lock()
		git, ok := f.folders[in.Path]
		f.mu.Unlock()
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ExistsResponse{Exists: ok, Git: ok && git})
	case runnerapi.PathLimits:
		raw, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(raw))
		var in runnerapi.LimitsRequest
		if !runnerapi.Decode(w, r, &in) {
			return
		}
		f.mu.Lock()
		f.limitReads++
		f.limitReq, f.limitBody = in, string(raw)
		snap := f.usage
		f.mu.Unlock()
		runnerapi.WriteJSON(w, http.StatusOK, snap)
	case runnerapi.PathFSList:
		var in runnerapi.FSRequest
		if !runnerapi.Decode(w, r, &in) {
			return
		}
		f.mu.Lock()
		f.listed = append(f.listed, in.Root)
		f.mu.Unlock()
		runnerapi.WriteJSON(w, http.StatusOK, projectfs.Listing{Path: in.Path, Entries: []projectfs.Entry{}})
	default:
		runnerapi.WriteError(w, http.StatusNotFound, "", "no such operation")
	}
}

func (f *fakeRunnerAPI) setUsage(providers ...limits.Provider) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.usage = limits.Snapshot{Providers: providers, GeneratedAt: time.Now().UTC()}
}

// setRunnerClaudeUsage stores what Claude Code last reported on a runner: a
// runner itself says nothing of Claude's plan usage.
func setRunnerClaudeUsage(t *testing.T, o *Orchestrator, runnerID string, providers ...limits.Provider) {
	t.Helper()
	for _, p := range providers {
		windows, err := json.Marshal(p.Windows)
		if err != nil {
			t.Fatal(err)
		}
		now := time.Now()
		if err := o.st.SaveClaudeRunUsage(context.Background(), store.ClaudeRunUsage{
			RunnerID: runnerID, Account: p.Account, SignIn: claudeIdentity{}.signIn(),
			Windows: string(windows), RunStartedAt: now, ReadAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	o.forgetRunnerProbes(runnerID)
}

func (f *fakeRunnerAPI) setPressure(avg10 float64, available bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pressure = runnerapi.PressureResponse{Avg10: avg10, Available: available}
}

func (f *fakeRunnerAPI) limitsRequest() runnerapi.LimitsRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.limitReq
}

func (f *fakeRunnerAPI) limitsBody() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.limitBody
}

// A runner is asked for the other agents only and never sent a sign-in. Its
// Claude rows are what Claude Code reported there: a held token's is the same
// account everywhere, the runner's own sign-in is not this machine's.
func TestReadRunnerLimitsSendsNoSignIn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	work, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Work", ConfigDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "claude", Account: work.ID, Method: model.LoginOAuthToken, Value: heldClaudeToken}); err != nil {
		t.Fatal(err)
	}
	api := &fakeRunnerAPI{folders: map[string]bool{}}
	api.setUsage(limits.Provider{Kind: limits.KindCodex, Status: limits.StatusOK}, limits.Provider{Kind: limits.KindClaude, Account: "default", Plan: "older runner"})
	connectFakeRunnerAPI(t, o, "remote", t.TempDir(), api)
	started := time.Now().Add(time.Minute)
	own := claudeIdentity{}.signIn()
	for _, u := range []store.ClaudeRunUsage{
		{Account: work.ID, SignIn: claudeTokenSignIn, Windows: `[{"key":"weekly","percent":30}]`},
		{RunnerID: "remote", Account: "default", SignIn: own, Windows: `[{"key":"weekly","percent":20}]`},
		{Account: "default", SignIn: own, Windows: `[{"key":"weekly","percent":10}]`},
	} {
		u.RunStartedAt, u.ReadAt = started, started
		if err := st.SaveClaudeRunUsage(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	snap, err := o.readRunnerLimits(ctx, "remote", false)
	if err != nil {
		t.Fatalf("readRunnerLimits: %v", err)
	}
	if req := api.limitsRequest(); len(req.Kinds) == 0 || slices.Contains(req.Kinds, limits.KindClaude) {
		t.Errorf("asked the runner for %v; want every agent but Claude", req.Kinds)
	}
	if body := api.limitsBody(); strings.Contains(body, "held") || strings.Contains(body, heldClaudeToken) {
		t.Errorf("the runner was sent %s; want no sign-in", body)
	}
	if p := snap.Providers; len(p) != 3 || p[0].Account != "default" || p[0].Windows[0].Percent != 20 ||
		p[1].Account != work.ID || p[1].Windows[0].Percent != 30 || p[2].Kind != limits.KindCodex {
		t.Fatalf("rows = %+v", p)
	}
}

// handlerTransport serves a client's requests from a handler in the test.
type handlerTransport struct{ h http.Handler }

func (ht handlerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	ht.h.ServeHTTP(rec, r)
	return rec.Result(), nil
}

// stopQueueLoop ends the background scheduler, so a test drives placement
// itself: a fake runner has no terminal host for a start to reach.
func stopQueueLoop(o *Orchestrator) {
	o.schedCancel()
}

// connectFakeRunnerAPI marks a runner connected with api answering its
// operations and home as its home; it has claude and codex.
func connectFakeRunnerAPI(t *testing.T, o *Orchestrator, id, home string, api http.Handler) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	rc := &runnerConn{
		id:     id,
		hello:  tunnel.Hello{Home: home, Agents: []string{"claude", "codex"}, Features: []string{tunnel.FeatureReview, runnerapi.FeaturePressure}},
		api:    runnerapi.Client{HTTP: &http.Client{Transport: handlerTransport{api}}},
		facts:  &runnerapi.Facts{OS: "linux", Home: home, DataDir: home + "/data"},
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

func createPooledTask(t *testing.T, st *store.Store, id, repo string, labels []string, created time.Time) {
	t.Helper()
	if err := st.CreateTask(context.Background(), model.Task{
		ID: id, Title: id, Prompt: "do " + id, RepoPath: repo, AgentKind: "claude",
		Status: model.TaskQueued, AutoStart: true, RunnerPool: true, RunnerLabels: labels,
		CreatedAt: created, UpdatedAt: created,
	}); err != nil {
		t.Fatalf("CreateTask %s: %v", id, err)
	}
}

func mustRunner(t *testing.T, st *store.Store, name string, limit int, labels ...string) *store.RunnerRecord {
	t.Helper()
	r, err := st.CreateRunner(context.Background(), store.RunnerRecord{
		Name: name, TokenSHA256: "sum-" + name, MaxConcurrent: limit, Labels: labels,
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func releaseReservations(o *Orchestrator) {
	o.mu.Lock()
	clear(o.admitted)
	o.mu.Unlock()
}

func TestCleanRunnerLabels(t *testing.T) {
	got, err := cleanRunnerLabels([]string{" GPU", "macos", "gpu", "", "cuda-12.4"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"cuda-12.4", "gpu", "macos"}; !slices.Equal(got, want) {
		t.Fatalf("labels = %v, want %v", got, want)
	}
	for _, bad := range []string{"-gpu", "gpu box", "gpü", "a/b", "x234567890123456789012345678901234"} {
		if _, err := cleanRunnerLabels([]string{bad}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("label %q: err = %v, want invalid", bad, err)
		}
	}
	many := make([]string, maxRunnerLabels+1)
	for i := range many {
		many[i] = "l" + string(rune('a'+i))
	}
	if _, err := cleanRunnerLabels(many); !errors.Is(err, ErrInvalid) {
		t.Fatalf("%d labels: err = %v, want invalid", len(many), err)
	}
}

func TestExpandRunnerHome(t *testing.T) {
	cases := []struct {
		path, home, want string
		ok               bool
	}{
		{"~/src/app", "/home/a", "/home/a/src/app", true},
		{"~", "/Users/b/", "/Users/b", true},
		{"/srv/app", "", "/srv/app", true},
		{"~/src/app", "", "", false},
		{"src/app", "/home/a", "", false},
	}
	for _, c := range cases {
		got, ok := expandRunnerHome(c.path, c.home)
		if got != c.want || ok != c.ok {
			t.Fatalf("expandRunnerHome(%q, %q) = %q, %v; want %q, %v", c.path, c.home, got, ok, c.want, c.ok)
		}
	}
}

// The runner with the most free slots wins; a full runner and one whose
// folder already holds the per-repository limit are passed over.
func TestPickRunnerPrefersMostFreeSlots(t *testing.T) {
	slots := slotsByMachine{}
	slots.of("a").used = 1
	slots.of("b").used = 1
	slots.of("c").used = 0
	slots.of("c").byRepo["/x"] = 2
	limits := machineLimitsMap{local: 4, runners: map[string]int{"a": 1, "b": 3, "c": 8}}
	choices := []poolChoice{{runnerID: "a", repo: "/x"}, {runnerID: "b", repo: "/x"}, {runnerID: "c", repo: "/x"}}
	got, ok := pickRunner(choices, slots, limits, 2)
	if !ok || got.runnerID != "b" {
		t.Fatalf("picked %+v (%v), want b", got, ok)
	}
	// Without a per-repository limit c has the most room.
	if got, _ := pickRunner(choices, slots, limits, 0); got.runnerID != "c" {
		t.Fatalf("picked %+v, want c", got)
	}
	// A runner out of plan usage is taken only when no other has room.
	choices[2].extra = true
	if got, _ := pickRunner(choices, slots, limits, 0); got.runnerID != "b" {
		t.Fatalf("picked %+v, want b before extra usage on c", got)
	}
	slots.of("b").used = 3
	if got, _ := pickRunner(choices, slots, limits, 0); got.runnerID != "c" {
		t.Fatalf("picked %+v, want c once the others are full", got)
	}
	if got, ok := pickRunner(choices[:2], slots, limits, 0); ok {
		t.Fatalf("picked %+v from full runners", got)
	}
}

// A pooled task goes to the runner of its pool that has room, its folder
// there ("~" is that runner's home), and keeps it once placed.
func TestQueuePlacesPooledTaskOnRunnerWithRoom(t *testing.T) {
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 4
		c.Queue.MaxPerRepo = 4
	})
	stopQueueLoop(o)
	ctx := context.Background()
	full := mustRunner(t, st, "full", 1, "gpu")
	roomy := mustRunner(t, st, "roomy", 3, "gpu", "linux")
	plain := mustRunner(t, st, "plain", 4)
	for _, r := range []struct {
		rec  *store.RunnerRecord
		home string
	}{{full, "/home/f"}, {roomy, "/home/r"}, {plain, "/home/p"}} {
		connectFakeRunnerAPI(t, o, r.rec.ID, r.home, &fakeRunnerAPI{folders: map[string]bool{r.home + "/src/app": true}})
	}
	base := time.Now().UTC()
	createRunnerTask(t, st, "tsk_busy", full.ID, "/home/f/src/app", model.TaskRunning, base)
	mustCreateRunRow(t, st, "run_busy", "tsk_busy", full.ID)
	createPooledTask(t, st, "tsk_p1", "~/src/app", []string{"gpu"}, base.Add(time.Second))
	createPooledTask(t, st, "tsk_p2", "~/src/app", []string{"gpu"}, base.Add(2*time.Second))

	queued, err := st.QueuedTasks(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pass, held := o.placePooled(ctx, queued, nil, nil)
	if len(held) != 0 {
		t.Fatalf("held %v", held)
	}
	if got := pass["tsk_p1"]; len(got) != 2 {
		t.Fatalf("choices of tsk_p1 = %+v, want the two gpu runners", got)
	}
	admitted, stale, err := o.admitQueued(ctx, o.currentQueueEpoch(), queued, nil, held, pass)
	if err != nil || stale {
		t.Fatalf("admitQueued: %v (stale=%v)", err, stale)
	}
	defer releaseReservations(o)
	if len(admitted) != 2 {
		t.Fatalf("admitted %d tasks, want 2", len(admitted))
	}
	for _, a := range admitted {
		if a.RunnerID != roomy.ID || a.RepoPath != "/home/r/src/app" {
			t.Fatalf("%s placed on %s at %s, want roomy at /home/r/src/app", a.ID, a.RunnerID, a.RepoPath)
		}
	}

	if err := o.placeAdmitted(ctx, admitted[0]); err != nil {
		t.Fatalf("placeAdmitted: %v", err)
	}
	got, err := st.GetTask(ctx, "tsk_p1")
	if err != nil {
		t.Fatal(err)
	}
	if got.RunnerID != roomy.ID || got.RepoPath != "/home/r/src/app" || !got.RunnerPool || !slices.Equal(got.RunnerLabels, []string{"gpu"}) {
		t.Fatalf("stored task = runner %q repo %q pool %v labels %v", got.RunnerID, got.RepoPath, got.RunnerPool, got.RunnerLabels)
	}
	if p := eventPayload(t, st, "tsk_p1", eventRunnerPlaced); p["runner"] != roomy.ID || p["repo"] != "/home/r/src/app" {
		t.Fatalf("%s payload = %v", eventRunnerPlaced, p)
	}
	// A second admission of the same placement is fine; another runner is not.
	if err := o.placeAdmitted(ctx, admitted[0]); err != nil {
		t.Fatalf("placeAdmitted again: %v", err)
	}
	other := admitted[0]
	other.RunnerID, other.RepoPath = plain.ID, "/home/p/src/app"
	if err := o.placeAdmitted(ctx, other); !errors.Is(err, ErrConflict) {
		t.Fatalf("placing a placed task elsewhere: err = %v, want conflict", err)
	}
}

// A pool passes over a runner whose own sign-in is out of plan usage; when
// every runner of the pool is, the task is held until the first resets, and
// released once one has headroom again.
func TestPoolPassesOverRunnerOutOfPlanUsage(t *testing.T) {
	o, st, local := newUsageQueueTest(t)
	stopQueueLoop(o)
	ctx := context.Background()
	// This server's own account is fine: it says nothing about a runner's.
	local.set(claudeUsage("default"))
	a := mustRunner(t, st, "a", 2, "gpu")
	b := mustRunner(t, st, "b", 2, "gpu")
	soon := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	later := soon.Add(time.Hour)
	apiA := &fakeRunnerAPI{folders: map[string]bool{"/srv/app": true}}
	apiB := &fakeRunnerAPI{folders: map[string]bool{"/srv/app": true}}
	connectFakeRunnerAPI(t, o, a.ID, "/home/a", apiA)
	connectFakeRunnerAPI(t, o, b.ID, "/home/b", apiB)
	setRunnerClaudeUsage(t, o, a.ID, claudeUsage("default", fullWindow(later)))
	setRunnerClaudeUsage(t, o, b.ID, claudeUsage("default"))
	createPooledTask(t, st, "tsk_pool", "/srv/app", []string{"gpu"}, time.Now().UTC())

	queued, _ := st.QueuedTasks(ctx)
	pass, held := o.placePooled(ctx, queued, nil, nil)
	if held["tsk_pool"] || len(pass["tsk_pool"]) != 1 || pass["tsk_pool"][0].runnerID != b.ID {
		t.Fatalf("choices = %+v held = %v, want only b", pass["tsk_pool"], held)
	}

	setRunnerClaudeUsage(t, o, b.ID, claudeUsage("default", fullWindow(soon)))
	queued, _ = st.QueuedTasks(ctx)
	pass, held = o.placePooled(ctx, queued, nil, nil)
	if !held["tsk_pool"] || len(pass["tsk_pool"]) != 0 {
		t.Fatalf("choices = %+v held = %v, want held", pass["tsk_pool"], held)
	}
	task, _ := st.GetTask(ctx, "tsk_pool")
	h := task.QueueHold
	if h == nil || h.Reason != model.QueueHoldUsageExhausted || !h.Pool || h.Runner != "" || h.ResetsAt == nil || !h.ResetsAt.Equal(soon) {
		t.Fatalf("hold = %+v, want a pool hold until %s", h, soon)
	}
	if got := eventTypes(t, st, "tsk_pool")[eventQueueHeld]; got != 1 {
		t.Fatalf("%s events = %d, want 1", eventQueueHeld, got)
	}

	setRunnerClaudeUsage(t, o, a.ID, claudeUsage("default"))
	queued, _ = st.QueuedTasks(ctx)
	pass, held = o.placePooled(ctx, queued, nil, nil)
	if held["tsk_pool"] || len(pass["tsk_pool"]) != 1 || pass["tsk_pool"][0].runnerID != a.ID {
		t.Fatalf("choices = %+v held = %v, want a", pass["tsk_pool"], held)
	}
	if task, _ := st.GetTask(ctx, "tsk_pool"); task.QueueHold != nil {
		t.Fatalf("hold = %+v after a runner has headroom", task.QueueHold)
	}

	// Held again, then its runners go away: the hold no longer explains the
	// wait, so it is released as unknown.
	setRunnerClaudeUsage(t, o, a.ID, claudeUsage("default", fullWindow(later)))
	queued, _ = st.QueuedTasks(ctx)
	if _, held = o.placePooled(ctx, queued, nil, nil); !held["tsk_pool"] {
		t.Fatal("not held again")
	}
	o.runnersMu.Lock()
	clear(o.runnerConns)
	o.runnersMu.Unlock()
	queued, _ = st.QueuedTasks(ctx)
	if _, held = o.placePooled(ctx, queued, nil, nil); held["tsk_pool"] {
		t.Fatal("held with no runner connected")
	}
	task, _ = st.GetTask(ctx, "tsk_pool")
	if task.QueueHold != nil {
		t.Fatalf("hold = %+v with no runner connected", task.QueueHold)
	}
	if p := eventPayload(t, st, "tsk_pool", eventQueueReleased); p["reason"] != "usage_unknown" {
		t.Fatalf("last release = %v", p)
	}
}

// A pool passes over a runner under memory pressure; when every runner that
// could take it is under pressure the pooled task is held, with the pool on
// the hold and the reading on the timeline once however it moves. Easing a
// runner releases the hold and places the task there.
func TestPoolSkipsRunnersUnderMemoryPressure(t *testing.T) {
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 4
		c.Queue.MaxPerRepo = 4
		c.Queue.HoldAboveMemoryPressure = 20
	})
	stopQueueLoop(o)
	setMemoryPressure(t, o)(0)
	ctx := context.Background()
	a := mustRunner(t, st, "a", 2, "gpu")
	b := mustRunner(t, st, "b", 2, "gpu")
	apiA := &fakeRunnerAPI{folders: map[string]bool{"/srv/app": true}}
	apiB := &fakeRunnerAPI{folders: map[string]bool{"/srv/app": true}}
	apiA.setPressure(35.5, true)
	apiB.setPressure(0, true)
	connectFakeRunnerAPI(t, o, a.ID, "/home/a", apiA)
	connectFakeRunnerAPI(t, o, b.ID, "/home/b", apiB)
	createPooledTask(t, st, "tsk_pool_mem", "/srv/app", []string{"gpu"}, time.Now().UTC())

	queued, _ := st.QueuedTasks(ctx)
	gates := o.memoryGatesFor(ctx, queued)
	pass, held := o.placePooledGated(ctx, queued, nil, nil, gates)
	if held["tsk_pool_mem"] || len(pass["tsk_pool_mem"]) != 1 || pass["tsk_pool_mem"][0].runnerID != b.ID {
		t.Fatalf("choices = %+v held = %v, want only b", pass["tsk_pool_mem"], held)
	}
	admitted, stale, err := o.admitQueued(ctx, o.currentQueueEpoch(), queued, nil, held, pass)
	if err != nil || stale || len(admitted) != 1 || admitted[0].RunnerID != b.ID {
		t.Fatalf("admitted %+v stale=%v err=%v, want b", admitted, stale, err)
	}
	releaseReservations(o)

	// Both runners under pressure: held as a pool hold.
	apiA.setPressure(35.5, true)
	apiB.setPressure(30, true)
	queued, _ = st.QueuedTasks(ctx)
	gates = o.memoryGatesFor(ctx, queued)
	pass, held = o.placePooledGated(ctx, queued, nil, nil, gates)
	if !held["tsk_pool_mem"] || len(pass["tsk_pool_mem"]) != 0 {
		t.Fatalf("choices = %+v held = %v, want held", pass["tsk_pool_mem"], held)
	}
	task, _ := st.GetTask(ctx, "tsk_pool_mem")
	h := task.QueueHold
	if h == nil || h.Reason != model.QueueHoldMemoryPressure || !h.Pool || h.Runner != "" ||
		!strings.Contains(h.Message, "20%") || !strings.Contains(h.Message, "every runner") {
		t.Fatalf("hold = %+v, want a pool memory hold", h)
	}
	if got := eventTypes(t, st, "tsk_pool_mem")[eventQueueHeld]; got != 1 {
		t.Fatalf("%s events = %d, want 1", eventQueueHeld, got)
	}
	payload := eventPayload(t, st, "tsk_pool_mem", eventQueueHeld)
	if payload["hold_reason"] != model.QueueHoldMemoryPressure || payload["pool"] != true ||
		payload["threshold"] != float64(20) || payload["memory_pressure"] != 35.5 {
		t.Fatalf("held payload = %v", payload)
	}
	since := h.Since

	// A reading that moves but stays over rewrites nothing.
	apiA.setPressure(48, true)
	apiB.setPressure(42, true)
	queued, _ = st.QueuedTasks(ctx)
	gates = o.memoryGatesFor(ctx, queued)
	if _, held = o.placePooledGated(ctx, queued, nil, nil, gates); !held["tsk_pool_mem"] {
		t.Fatal("not held after another reading")
	}
	if got := eventTypes(t, st, "tsk_pool_mem")[eventQueueHeld]; got != 1 {
		t.Fatalf("%s events = %d after another reading, want 1", eventQueueHeld, got)
	}
	if task, _ = st.GetTask(ctx, "tsk_pool_mem"); task.QueueHold == nil || !task.QueueHold.Since.Equal(since) {
		t.Fatalf("hold = %+v after another reading, want the same hold since %s", task.QueueHold, since)
	}

	// One runner eases: the hold is released and it is a choice again.
	apiB.setPressure(20, true)
	queued, _ = st.QueuedTasks(ctx)
	gates = o.memoryGatesFor(ctx, queued)
	pass, held = o.placePooledGated(ctx, queued, nil, nil, gates)
	if held["tsk_pool_mem"] || len(pass["tsk_pool_mem"]) != 1 || pass["tsk_pool_mem"][0].runnerID != b.ID {
		t.Fatalf("choices = %+v held = %v, want only b", pass["tsk_pool_mem"], held)
	}
	if task, _ = st.GetTask(ctx, "tsk_pool_mem"); task.QueueHold != nil {
		t.Fatalf("hold = %+v after a runner eased", task.QueueHold)
	}
	types := eventTypes(t, st, "tsk_pool_mem")
	if types[eventQueueHeld] != 1 || types[eventQueueReleased] != 1 {
		t.Fatalf("events = %v, want one held and one released", types)
	}
	if reason := eventPayload(t, st, "tsk_pool_mem", eventQueueReleased)["reason"]; reason != "memory_pressure_eased" {
		t.Fatalf("release reason = %v, want memory_pressure_eased", reason)
	}

	// A person's start goes ahead even while every runner is under pressure.
	createPooledTask(t, st, "tsk_pool_manual", "/srv/app", []string{"gpu"}, time.Now().UTC().Add(time.Second))
	apiA.setPressure(50, true)
	apiB.setPressure(40, true)
	queued, _ = st.QueuedTasks(ctx)
	gates = o.memoryGatesFor(ctx, queued)
	if _, held = o.placePooledGated(ctx, queued, nil, nil, gates); !held["tsk_pool_manual"] {
		t.Fatal("manual task was not held")
	}
	manualTask, _ := st.GetTask(ctx, "tsk_pool_manual")
	placed, err := o.placeForStart(ctx, *manualTask, false)
	if err != nil {
		t.Fatalf("manual placement under pressure: %v", err)
	}
	if placed.RunnerID != a.ID && placed.RunnerID != b.ID {
		t.Fatalf("manual placement = runner %q, want a or b", placed.RunnerID)
	}
}

// The memory hold of a pooled task with one candidate runner names it.
func TestPoolMemoryHoldNamesSoleRunner(t *testing.T) {
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Queue.MaxConcurrent = 4
		c.Queue.MaxPerRepo = 4
		c.Queue.HoldAboveMemoryPressure = 20
	})
	stopQueueLoop(o)
	setMemoryPressure(t, o)(0)
	ctx := context.Background()
	r := mustRunner(t, st, "gpu-box", 2, "gpu")
	api := &fakeRunnerAPI{folders: map[string]bool{"/srv/app": true}}
	api.setPressure(40, true)
	connectFakeRunnerAPI(t, o, r.ID, "/home/gpu", api)
	createPooledTask(t, st, "tsk_solo_mem", "/srv/app", []string{"gpu"}, time.Now().UTC())
	queued, _ := st.QueuedTasks(ctx)
	gates := o.memoryGatesFor(ctx, queued)
	if _, held := o.placePooledGated(ctx, queued, nil, nil, gates); !held["tsk_solo_mem"] {
		t.Fatal("sole runner under pressure did not hold the task")
	}
	task, _ := st.GetTask(ctx, "tsk_solo_mem")
	h := task.QueueHold
	if h == nil || h.Reason != model.QueueHoldMemoryPressure || !h.Pool || h.Runner != r.ID ||
		!strings.Contains(h.Message, "gpu-box") || !strings.Contains(h.Message, "20%") {
		t.Fatalf("hold = %+v, want a pool memory hold naming runner %s", h, r.ID)
	}
	if payload := eventPayload(t, st, "tsk_solo_mem", eventQueueHeld); payload["runner"] != r.ID || payload["pool"] != true {
		t.Fatalf("held payload = %v", payload)
	}
}

// A task on a runner is held by that runner's own plan usage, and its hold
// names the runner; this server's tasks still follow this server's reading.
func TestRunnerTaskHeldByItsRunnersPlanUsage(t *testing.T) {
	o, st, local := newUsageQueueTest(t)
	stopQueueLoop(o)
	ctx := context.Background()
	local.set(claudeUsage("default"))
	r := mustRunner(t, st, "box", 2)
	api := &fakeRunnerAPI{}
	resets := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	connectFakeRunnerAPI(t, o, r.ID, "/home/box", api)
	setRunnerClaudeUsage(t, o, r.ID, claudeUsage("default", fullWindow(resets)))
	away := mustRunner(t, st, "away", 2)
	base := time.Now().UTC()
	createRunnerTask(t, st, "tsk_remote", r.ID, "/srv/app", model.TaskQueued, base)
	createRunnerTask(t, st, "tsk_local", "", t.TempDir(), model.TaskQueued, base.Add(time.Second))
	createRunnerTask(t, st, "tsk_away", away.ID, "/srv/app", model.TaskQueued, base.Add(2*time.Second))

	queued, _ := st.QueuedTasks(ctx)
	held := o.applyUsageHolds(ctx, queued, nil)
	if !held["tsk_remote"] || held["tsk_local"] || held["tsk_away"] {
		t.Fatalf("held = %v, want only tsk_remote", held)
	}
	task, _ := st.GetTask(ctx, "tsk_remote")
	if h := task.QueueHold; h == nil || h.Runner != r.ID || h.ResetsAt == nil || !h.ResetsAt.Equal(resets) {
		t.Fatalf("hold = %+v, want one naming runner %s", h, r.ID)
	}
	var exhausted *UsageExhaustedError
	err := o.checkUsageHold(ctx, *task)
	if !errors.As(err, &exhausted) || exhausted.Hold.Runner != r.ID {
		t.Fatalf("manual start check: %v", err)
	}
	if want := "on runner box, "; len(exhausted.Message) < len(want) || exhausted.Message[:len(want)] != want {
		t.Fatalf("message = %q, want it to name the runner", exhausted.Message)
	}
	// The pass and the manual check share the runner's cached reading.
	if api.limitReads != 1 {
		t.Fatalf("runner usage read %d times, want 1", api.limitReads)
	}
}

// Placing a pooled task by hand: the runner with room, or a refusal that
// says why none can take it.
func TestPlaceForStart(t *testing.T) {
	o, st, local := newUsageQueueTest(t)
	stopQueueLoop(o)
	ctx := context.Background()
	local.set(claudeUsage("default"))
	r := mustRunner(t, st, "solo", 1, "gpu")
	api := &fakeRunnerAPI{folders: map[string]bool{"/home/s/app": true}}
	createPooledTask(t, st, "tsk_hand", "~/app", []string{"gpu"}, time.Now().UTC())
	task, _ := st.GetTask(ctx, "tsk_hand")

	var offline *RunnerOfflineError
	if _, err := o.placeForStart(ctx, *task, false); !errors.As(err, &offline) {
		t.Fatalf("no runner connected: err = %v, want runner offline", err)
	}
	connectFakeRunnerAPI(t, o, r.ID, "/home/s", api)

	setRunnerClaudeUsage(t, o, r.ID, claudeUsage("default", fullWindow(time.Now().Add(time.Hour))))
	var exhausted *UsageExhaustedError
	if _, err := o.placeForStart(ctx, *task, false); !errors.As(err, &exhausted) || !exhausted.Hold.Pool {
		t.Fatalf("runner out of usage: err = %v, want usage exhausted", err)
	}
	placed, err := o.placeForStart(ctx, *task, true)
	if err != nil {
		t.Fatalf("forced placement: %v", err)
	}
	if placed.RunnerID != r.ID || placed.RepoPath != "/home/s/app" {
		t.Fatalf("placed on %q at %q", placed.RunnerID, placed.RepoPath)
	}
	if _, err := o.placeForStart(ctx, *task, true); !errors.Is(err, ErrConflict) {
		t.Fatalf("placing twice: err = %v, want conflict", err)
	}
}

// A task asks for a pool, or inherits its project's; the pool must have a
// runner, and a pool and a runner exclude each other.
func TestCreateTaskInPool(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	stopQueueLoop(o)
	ctx := context.Background()
	gpuBox := mustRunner(t, st, "gpu-box", 0, "gpu")
	project, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host",
		Name: strp("remote"), Path: strp("/srv/only-on-runners"),
		RunnerPool: ptrBool(true), RunnerLabels: &[]string{"GPU"}, RunnerPath: strp("~/src/app"),
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if !project.RunnerPool || !slices.Equal(project.RunnerLabels, []string{"gpu"}) || !project.RunnerOnly {
		t.Fatalf("project pool = %v labels = %v runner_only = %v", project.RunnerPool, project.RunnerLabels, project.RunnerOnly)
	}
	view, err := o.CreateTask(ctx, CreateTaskInput{ProjectID: project.ID, Prompt: "train the model", AgentKind: "claude"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if !view.RunnerPool || view.RunnerID != "" || view.RepoPath != "~/src/app" || !slices.Equal(view.RunnerLabels, []string{"gpu"}) {
		t.Fatalf("task pool = %v runner = %q repo = %q labels = %v", view.RunnerPool, view.RunnerID, view.RepoPath, view.RunnerLabels)
	}
	// This machine, explicitly.
	if _, err := o.CreateTask(ctx, CreateTaskInput{ProjectID: project.ID, Prompt: "here", AgentKind: "claude", RunnerID: strp("")}); err == nil {
		t.Fatal("a task on this machine in a folder only the runners have was accepted")
	}
	if _, err := o.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, Prompt: "macs", AgentKind: "claude", RunnerPool: ptrBool(true), RunnerLabels: &[]string{"macos"},
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("pool without a runner: err = %v, want invalid", err)
	}
	if _, err := o.CreateTask(ctx, CreateTaskInput{
		ProjectID: project.ID, Prompt: "both", AgentKind: "claude", RunnerPool: ptrBool(true), RunnerID: strp("rnr_x"),
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("pool and runner: err = %v, want invalid", err)
	}

	// The runner is relabelled: the project's pool, sent back unchanged,
	// does not stop a rename; a new pool nobody is in still does.
	if _, err := o.UpdateRunner(ctx, gpuBox.ID, RunnerInput{Labels: &[]string{"cuda"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.UpdateProject(ctx, project.ID, ProjectInput{
		Name: strp("renamed"), RunnerPool: ptrBool(true), RunnerLabels: &[]string{"gpu"},
	}); err != nil {
		t.Fatalf("rename with the pool unchanged: %v", err)
	}
	if _, err := o.UpdateProject(ctx, project.ID, ProjectInput{RunnerLabels: &[]string{"macos"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a pool nobody is in: err = %v, want invalid", err)
	}
}

// A project whose folder exists only on its runner: checked there when the
// runner is connected, taken as given when it is not.
func TestRunnerOnlyProjectFolder(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	stopQueueLoop(o)
	ctx := context.Background()
	r := mustRunner(t, st, "box", 0)
	connectFakeRunnerAPI(t, o, r.ID, "/home/box", &fakeRunnerAPI{folders: map[string]bool{"/home/box/src/app": true}})
	p, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("app"), Path: strp("~/src/app"), RunnerID: strp(r.ID)})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if p.Path != "/home/box/src/app" || !p.RunnerOnly || !p.Git {
		t.Fatalf("project path = %q runner_only = %v git = %v", p.Path, p.RunnerOnly, p.Git)
	}
	if _, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("gone"), Path: strp("/home/box/src/missing"), RunnerID: strp(r.ID)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("missing folder: err = %v, want invalid", err)
	}
	away := mustRunner(t, st, "away", 0)
	q, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host", Name: strp("later"), Path: strp("/srv/later"), RunnerID: strp(away.ID)})
	if err != nil {
		t.Fatalf("project on a runner that is away: %v", err)
	}
	if !q.RunnerOnly || q.Git {
		t.Fatalf("runner_only = %v git = %v", q.RunnerOnly, q.Git)
	}
	// The files pane reads the checkout on the runner.
	if _, err := o.ProjectTree(ctx, p.ID, ""); err != nil {
		t.Fatalf("files pane: %v", err)
	}
	// A task in it starts in the runner's folder.
	view, err := o.CreateTask(ctx, CreateTaskInput{ProjectID: p.ID, Prompt: "fix it", AgentKind: "claude"})
	if err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if view.RunnerID != r.ID || view.RepoPath != "/home/box/src/app" {
		t.Fatalf("task runner = %q repo = %q", view.RunnerID, view.RepoPath)
	}
	// Switching its branch acts on the runner, which must serve the branch
	// operations: this one announces only the review operations.
	var unsupported *RunnerUnsupportedError
	if _, err := o.SwitchProjectBranch(ctx, p.ID, "main"); !errors.As(err, &unsupported) ||
		!strings.Contains(err.Error(), "update Delta Agent") {
		t.Fatalf("branch switch: err = %v, want runner_unsupported", err)
	}
}

// The files pane of a pooled project reads the checkout on a connected runner
// of the pool that has the folder, with "~" as that runner's home; a pooled
// task not placed yet has no branch to review.
func TestPoolProjectFilesPaneAndUnplacedReview(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	stopQueueLoop(o)
	ctx := context.Background()
	empty := mustRunner(t, st, "a-empty", 0, "gpu")
	full := mustRunner(t, st, "b-full", 0, "gpu")
	other := mustRunner(t, st, "c-other", 0, "macos")
	apiEmpty := &fakeRunnerAPI{folders: map[string]bool{}}
	apiFull := &fakeRunnerAPI{folders: map[string]bool{"/home/b/src/app": true}}
	apiOther := &fakeRunnerAPI{folders: map[string]bool{"/home/c/src/app": true}}
	connectFakeRunnerAPI(t, o, empty.ID, "/home/a", apiEmpty)
	connectFakeRunnerAPI(t, o, full.ID, "/home/b", apiFull)
	connectFakeRunnerAPI(t, o, other.ID, "/home/c", apiOther)
	p, err := o.CreateProject(ctx, ProjectInput{RunsIn: "host",
		Name: strp("pooled"), Path: strp("/srv/pooled"), RunnerPool: ptrBool(true),
		RunnerLabels: &[]string{"gpu"}, RunnerPath: strp("~/src/app"),
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if _, err := o.ProjectTree(ctx, p.ID, ""); err != nil {
		t.Fatalf("files pane: %v", err)
	}
	if len(apiFull.listed) != 1 || apiFull.listed[0] != "/home/b/src/app" || len(apiEmpty.listed)+len(apiOther.listed) != 0 {
		t.Fatalf("listed on a=%v b=%v c=%v", apiEmpty.listed, apiFull.listed, apiOther.listed)
	}

	view, err := o.CreateTask(ctx, CreateTaskInput{ProjectID: p.ID, Prompt: "train", AgentKind: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	task, _ := st.GetTask(ctx, view.ID)
	if _, err := o.gitFor(*task); !errors.Is(err, ErrConflict) {
		t.Fatalf("review of an unplaced task: err = %v, want conflict", err)
	}
}
