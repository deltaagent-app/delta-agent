package orchestrator

import (
	"context"
	"math"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/pricing"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/transcript"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// recoveryRunner serves a runner's log operations from a Claude folder of
// its own home with the transcript package, as the runner does.
type recoveryRunner struct {
	mu       sync.Mutex
	home     string
	reg      *transcript.Registry
	logs     map[string]transcript.Source
	opens    []runnerapi.TranscriptOpenRequest
	recounts []runnerapi.ClaudeLogRecountRequest
}

func newRecoveryRunner(home string) *recoveryRunner {
	return newRecoveryRunnerWithPrices(home, nil)
}

func newRecoveryRunnerWithPrices(home string, prices *pricing.Catalog) *recoveryRunner {
	return &recoveryRunner{home: home, reg: transcript.NewRegistry(transcript.Deps{HomeDir: home, Prices: prices}), logs: map[string]transcript.Source{}}
}

func (f *recoveryRunner) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch r.URL.Path {
	case runnerapi.PathTranscriptOpen:
		var in runnerapi.TranscriptOpenRequest
		if !runnerapi.Decode(w, r, &in) {
			return
		}
		f.opens = append(f.opens, in)
		dir := filepath.Join(f.home, ".claude")
		path, err := transcript.DetectClaudeLogIn(dir, in.Ref.Cwd, in.Ref.AgentSessionID)
		if err != nil {
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.TranscriptOpenResponse{})
			return
		}
		src, err := f.reg.For(transcript.RunRef{AgentKind: in.Ref.AgentKind, AgentSessionID: in.Ref.AgentSessionID,
			RepoPath: in.Ref.Cwd, Cwd: in.Ref.Cwd, ConfigDir: dir, Since: in.Since,
			PricingProvider: in.Ref.PricingProvider})
		if err != nil {
			runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
			return
		}
		h := "h" + strconv.Itoa(len(f.opens))
		f.logs[h] = src
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.TranscriptOpenResponse{Found: true, Handle: h, Session: in.Ref.AgentSessionID, Path: path})
	case runnerapi.PathTranscriptRead:
		var in runnerapi.TranscriptReadRequest
		if !runnerapi.Decode(w, r, &in) {
			return
		}
		msgs, cur, err := f.logs[in.Handle].Read(r.Context(), transcript.Cursor{Path: in.Cursor.Path, Offset: in.Cursor.Offset})
		if err != nil {
			runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
			return
		}
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.TranscriptReadResponse{Messages: msgs, Cursor: runnerapi.Cursor{Path: cur.Path, Offset: cur.Offset}})
	case runnerapi.PathTranscriptClose:
		var in runnerapi.HandleRequest
		if !runnerapi.Decode(w, r, &in) {
			return
		}
		delete(f.logs, in.Handle)
		runnerapi.WriteJSON(w, http.StatusOK, struct{}{})
	case runnerapi.PathClaudeLogRecount:
		var in runnerapi.ClaudeLogRecountRequest
		if !runnerapi.Decode(w, r, &in) {
			return
		}
		f.recounts = append(f.recounts, in)
		u, recorded, err := transcript.ClaudeLogUsageWithProvider(r.Context(), in.Path, in.PricingProvider, in.Since, in.Until, f.reg.Prices())
		if err != nil {
			runnerapi.WriteError(w, http.StatusNotFound, runnerapi.CodeNoTranscript, err.Error())
			return
		}
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ClaudeLogRecountResponse{Usage: runnerapi.UsageFrom(u), Recorded: recorded})
	default:
		runnerapi.WriteError(w, http.StatusNotFound, "", "no such operation")
	}
}

// connectRecoveryRunner connects runner id with api and home as its home.
func connectRecoveryRunner(t *testing.T, o *Orchestrator, id, home string, api http.Handler, features ...string) *runnerConn {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	rc := &runnerConn{
		id:     id,
		hello:  tunnel.Hello{Home: home, Features: append([]string{runnerapi.FeatureMachine}, features...)},
		facts:  &runnerapi.Facts{OS: "linux", UID: 1000, Home: home, DataDir: filepath.Join(home, ".local", "share", "platform")},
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
	return rc
}

// An ended Claude run on a runner that kept terminal capture gets its
// conversation from the log on the runner once the runner connects,
// up to its own end, and its usage recounted there; the pass is
// not repeated on a reconnect, and a runner of an older build is not asked.
func TestRecoverRunnerTranscripts(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o, st := newTestOrchestrator(t)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: t.TempDir()})
	ctx := context.Background()
	t0 := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	end := t0.Add(5 * time.Minute)

	home := t.TempDir()
	logPath := filepath.Join(home, ".claude", "projects", "-runner-repo", "sess-r.jsonl")
	writeClaudeLog(t, logPath,
		claudeTextLine(t0, "u1", "user", "do the thing"),
		claudeTextLine(t0.Add(time.Minute), "a1", "assistant", "done on the runner"),
		claudeCallLine(t0.Add(time.Minute), "r1", 5, 40, 0, 300),
		claudeCostStateLine(0.10, 5, 40, 0, 300),
		claudeTextLine(t0.Add(time.Hour), "a2", "assistant", "a later attempt's reply"))
	api := newRecoveryRunner(home)
	rc := connectRecoveryRunner(t, o, "rnr_rec", home, api, runnerapi.FeatureUpkeep)
	old := newRecoveryRunner(home)
	rcOld := connectRecoveryRunner(t, o, "rnr_old", home, old)

	for _, id := range []string{"tsk_rec", "tsk_old"} {
		createTestTask(t, st, id, model.TaskReview)
	}
	createEndedRun(t, st, model.Run{
		ID: "run_rec", TaskID: "tsk_rec", Attempt: 1, AgentSessionID: "sess-r", RunnerID: "rnr_rec",
		HerdrSession: runnerSession("rnr_rec"), StartedAt: t0, EndedAt: &end,
	})
	createEndedRun(t, st, model.Run{
		ID: "run_old", TaskID: "tsk_old", Attempt: 1, AgentSessionID: "sess-r", RunnerID: "rnr_old",
		HerdrSession: runnerSession("rnr_old"), StartedAt: t0, EndedAt: &end,
	})
	for _, m := range []model.Message{
		{RunID: "run_rec", Role: model.RoleUser, Kind: model.KindText, Content: "do the thing", CreatedAt: t0},
		{RunID: "run_rec", Role: model.RoleAssistant, Kind: model.KindTerminal, Content: "screen", CreatedAt: t0.Add(time.Minute)},
	} {
		if _, err := st.AppendMessage(ctx, m); err != nil {
			t.Fatal(err)
		}
	}

	// This machine's boot pass leaves a runner's runs alone.
	o.recoverEndedTranscripts(ctx)
	if len(api.opens) != 0 {
		t.Fatalf("boot recovery asked a runner: %+v", api.opens)
	}

	o.recoverRunnerTranscripts(rc)
	o.recoverRunnerTranscripts(rcOld)

	msgs, _, err := st.ListMessages(ctx, "run_rec", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range msgs {
		got = append(got, m.Content)
	}
	// The call record carries the text "x"; the later attempt's reply is past
	// the run's end.
	if want := []string{"do the thing", "done on the runner", "x"}; !slices.Equal(got, want) {
		t.Fatalf("run_rec messages = %q, want %q", got, want)
	}
	run, err := st.GetRun(ctx, "run_rec")
	if err != nil {
		t.Fatal(err)
	}
	if run.TranscriptPath != logPath {
		t.Errorf("transcript path = %q, want the runner's %q", run.TranscriptPath, logPath)
	}
	want := model.Usage{Input: 5, Output: 40, CacheWrite: 300, CostUSD: 0.10, Model: "claude-opus-5-5"}
	if run.Usage == nil || *run.Usage != want {
		t.Errorf("usage = %+v, want %+v", run.Usage, want)
	}
	if len(api.opens) != 1 || api.opens[0].Prompt != "do the thing" || !api.opens[0].StartedAt.Equal(t0) ||
		!api.opens[0].Until.Equal(end.Add(time.Minute)) || api.opens[0].Ref.AgentSessionID != "sess-r" ||
		api.opens[0].ContextUntil == nil || !api.opens[0].ContextUntil.Equal(end) {
		t.Errorf("runner asked to open %+v", api.opens)
	}
	if len(api.recounts) != 1 || api.recounts[0].Path != logPath || !api.recounts[0].Until.Equal(end) {
		t.Errorf("runner asked to recount %+v", api.recounts)
	}
	if len(api.logs) != 0 {
		t.Errorf("logs left open on the runner: %v", api.logs)
	}
	if ev := lastEvent(t, o, "tsk_rec", "transcript.recovered"); ev == nil {
		t.Error("no transcript.recovered event")
	}
	if len(old.opens) != 0 {
		t.Errorf("an older runner was asked: %+v", old.opens)
	}

	// A reconnect does not run the pass again.
	o.recoverRunnerTranscripts(rc)
	if len(api.opens) != 1 {
		t.Errorf("a second pass opened %d logs", len(api.opens)-1)
	}
}

// A runner's ended Claude run that a reconcile finds lost is recounted on
// its runner, as one here is recounted from its log.
func TestEndLostRunnerRunRecountsOnTheRunner(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	t0 := time.Now().UTC().Add(-time.Hour)
	home := t.TempDir()
	logPath := filepath.Join(home, ".claude", "projects", "-runner-repo", "sess-l.jsonl")
	writeClaudeLog(t, logPath, claudeCallLine(t0, "r1", 3, 9, 0, 0), claudeCostStateLine(0.02, 3, 9, 0, 0))
	api := newRecoveryRunner(home)
	connectRecoveryRunner(t, o, "rnr_lost", home, api, runnerapi.FeatureUpkeep)
	createTestTask(t, st, "tsk_lost", model.TaskRunning)
	run := model.Run{
		ID: "run_lost", TaskID: "tsk_lost", Attempt: 1, AgentKind: "claude", AgentSessionID: "sess-l",
		TranscriptPath: logPath, RunnerID: "rnr_lost", HerdrSession: runnerSession("rnr_lost"),
		Status: model.RunRunning, StartedAt: t0, LastActivityAt: t0,
	}
	if err := st.CreateRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	if !o.endLostRun(ctx, run, "agent_exited", map[string]any{}) {
		t.Fatal("endLostRun reported the task gone")
	}
	got, err := st.GetRun(ctx, "run_lost")
	if err != nil {
		t.Fatal(err)
	}
	if got.Usage == nil || got.Usage.Input != 3 || got.Usage.Output != 9 || got.Usage.CostUSD != 0.02 {
		t.Fatalf("usage = %+v, want the runner's recount", got.Usage)
	}
	if len(api.recounts) != 1 || api.recounts[0].Path != logPath {
		t.Fatalf("recounts = %+v", api.recounts)
	}
}

// A Claude Code run on an OpenCode Go model is recovered and recounted on
// its runner with the task's pricing provider: the runner reprices the log's
// cost-state record from Go's entries and stores Go's cost.
func TestRecoverRunnerTranscriptsPricesOpenCodeGoModels(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	o, st := newTestOrchestrator(t)
	prices := testCatalog(t, `{
		"anthropic": {"models": {"claude-opus-4-5": {"cost": {"input": 5, "output": 25, "cache_read": 0.5, "cache_write": 6.25}}}},
		"opencode-go": {"models": {"glm-5.3": {"cost": {"input": 1, "output": 2, "cache_read": 0.1, "cache_write": 1}}}}
	}`)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: t.TempDir(), Prices: prices})
	ctx := context.Background()
	t0 := time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC)
	end := t0.Add(5 * time.Minute)

	home := t.TempDir()
	logPath := filepath.Join(home, ".claude", "projects", "-runner-repo", "sess-go.jsonl")
	writeClaudeLog(t, logPath,
		claudeTextLine(t0, "u1", "user", "do the Go thing"),
		claudeTextLine(t0.Add(time.Minute), "a1", "assistant", "done on Go"),
		claudeCallLineModel(t0.Add(time.Minute), "g1", "glm-5.3", 1000, 100, 500, 50),
		claudeCostStateModelLine(9.99, "glm-5.3", 1000, 100, 500, 50))
	api := newRecoveryRunnerWithPrices(home, prices)
	rc := connectRecoveryRunner(t, o, "rnr_go", home, api, runnerapi.FeatureUpkeep)

	if err := st.CreateTask(ctx, model.Task{
		ID: "tsk_go_rec", Title: "go recovery", Prompt: "do the Go thing", RepoPath: t.TempDir(),
		AgentKind: "claude", AgentModel: "opencode-go/glm-5.3", Status: model.TaskReview,
	}); err != nil {
		t.Fatal(err)
	}
	createEndedRun(t, st, model.Run{
		ID: "run_go_rec", TaskID: "tsk_go_rec", Attempt: 1, AgentSessionID: "sess-go", RunnerID: "rnr_go",
		HerdrSession: runnerSession("rnr_go"), StartedAt: t0, EndedAt: &end,
	})

	o.recoverRunnerTranscripts(rc)

	run, err := st.GetRun(ctx, "run_go_rec")
	if err != nil {
		t.Fatal(err)
	}
	wantCost := (1000*1 + 100*2 + 500*0.1 + 50*1) / 1e6
	if run.Usage == nil || run.Usage.Model != "glm-5.3" || math.Abs(run.Usage.CostUSD-wantCost) > 1e-12 {
		t.Fatalf("usage = %+v, want model glm-5.3 at Go cost %v", run.Usage, wantCost)
	}
	if len(api.opens) != 1 || api.opens[0].Ref.PricingProvider != "opencode-go" {
		t.Fatalf("opens = %+v, want one carrying pricing provider opencode-go", api.opens)
	}
	if len(api.recounts) != 1 || api.recounts[0].PricingProvider != "opencode-go" {
		t.Fatalf("recounts = %+v, want one carrying pricing provider opencode-go", api.recounts)
	}
}
