//go:build unix

package orchestrator

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
)

// sandboxRunnerFeatures are what a runner of this build says about the
// sandbox.
var sandboxRunnerFeatures = []string{runnerapi.FeatureContainer, runnerapi.FeatureSandbox, runnerapi.FeatureSandboxHosts,
	runnerapi.FeatureGitTask, runnerapi.FeatureTaskHome, runnerapi.FeatureAgentHome, runnerapi.FeatureSandboxReport}

// reportingRunner is a connected runner that answers what it can start with
// report, and counts the questions.
func reportingRunner(t *testing.T, o *Orchestrator, id string, report func() (int, runnerapi.SandboxReport), features ...string) (*fakeMachine, *atomic.Int32) {
	t.Helper()
	fm := connectMachineRunner(t, o, id, nil, features...)
	asked := &atomic.Int32{}
	fm.mux.HandleFunc("POST "+runnerapi.PathSandboxReport, func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		if status, out := report(); status == http.StatusOK {
			runnerapi.WriteJSON(w, status, out)
		} else {
			runnerapi.WriteError(w, status, "failed", "no")
		}
	})
	return fm, asked
}

func reports(r runnerapi.SandboxReport) func() (int, runnerapi.SandboxReport) {
	return func() (int, runnerapi.SandboxReport) { return http.StatusOK, r }
}

// A start in the sandbox is refused before anything is staged on a runner
// without an engine, and says why. An older runner is not asked, and a
// question that failed leaves the refusal to the runner's own preparation.
func TestStartOnARunnerThatCannotIsolate(t *testing.T) {
	old := sandboxRunnerFeatures[:len(sandboxRunnerFeatures)-1]
	const none = "no container runtime found: install Docker or Podman"
	for _, tc := range []struct {
		name       string
		sandbox    bool
		containers bool
		features   []string
		report     func() (int, runnerapi.SandboxReport)
		asked      int32
		want       string
	}{
		{"an engine", true, true, sandboxRunnerFeatures, reports(runnerapi.SandboxReport{Engine: "podman version 6.2.1"}), 1, ""},
		{"none", true, true, sandboxRunnerFeatures, reports(runnerapi.SandboxReport{Problem: none}), 1, none},
		{"bubblewrap only", true, true, sandboxRunnerFeatures, reports(runnerapi.SandboxReport{Problem: none, Bubblewrap: true}), 1, "bubblewrap works there, but"},
		{"no answer", true, true, sandboxRunnerFeatures, func() (int, runnerapi.SandboxReport) { return 500, runnerapi.SandboxReport{} }, 1, ""},
		{"does not report", true, true, old, reports(runnerapi.SandboxReport{Problem: none}), 0, ""},
		{"no sandbox there", true, true, old[:1], reports(runnerapi.SandboxReport{}), 0, "update the runner"},
		{"containers off", true, false, sandboxRunnerFeatures, reports(runnerapi.SandboxReport{Engine: "x"}), 0, "needs containers"},
		{"project without it", false, true, sandboxRunnerFeatures, reports(runnerapi.SandboxReport{Problem: none}), 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, _, _ := newPhase3Test(t, func(c *config.Config) { c.Container.Enabled = tc.containers })
			fm, asked := reportingRunner(t, o, "rnr_iso", tc.report, tc.features...)
			ctx := context.Background()
			p, err := o.st.CreateProject(ctx, model.Project{Name: "remote", Path: t.TempDir(), RunnerID: fm.id})
			if err == nil {
				err = o.st.SetProjectSandbox(ctx, p.ID, tc.sandbox)
			}
			if err != nil {
				t.Fatal(err)
			}
			err = o.refuseRunnerStart(ctx, model.Task{ID: "tsk_i", ProjectID: p.ID, RunnerID: fm.id, AgentKind: "codex"})
			if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("start = %v, want %q", err, tc.want)
			}
			var unsupported *RunnerUnsupportedError
			if err != nil && !errors.As(err, &unsupported) {
				t.Errorf("%T is not a runner_unsupported answer", err)
			}
			if got := asked.Load(); got != tc.asked {
				t.Errorf("asked %d times, want %d", got, tc.asked)
			}
		})
	}
}

// A runner that cannot switch Antigravity CLI's web search off is refused
// before anything is staged, in the two modes that need it.
func TestRunnerWithoutSearchSwitchIsRefusedFirst(t *testing.T) {
	o, _, _ := newPhase3Test(t, func(c *config.Config) { c.Container.Enabled = true })
	fm, _ := reportingRunner(t, o, "rnr_search", reports(runnerapi.SandboxReport{Engine: "docker"}), sandboxRunnerFeatures...)
	ctx := context.Background()
	p, err := o.st.CreateProject(ctx, model.Project{Name: "remote", Path: t.TempDir(), RunnerID: fm.id})
	if err == nil {
		err = o.st.SetProjectSandbox(ctx, p.ID, true)
	}
	if err != nil {
		t.Fatal(err)
	}
	for mode, refused := range map[model.PermissionMode]bool{model.PermissionReadOnly: true, model.PermissionSandbox: true, model.PermissionAsk: false, model.PermissionFull: false} {
		for _, kind := range []string{"agy", "claude"} {
			err := o.refuseRunnerStart(ctx, model.Task{ID: "tsk_s", ProjectID: p.ID, RunnerID: fm.id, AgentKind: kind, PermissionMode: mode})
			if got := errors.Is(err, errSandboxSearchOldRunner); got != (refused && kind == "agy") {
				t.Errorf("%s in %s: %v", kind, mode, err)
			}
		}
	}
}

// What the app shows follows the last report, and is asked for once while it
// is fresh.
func TestRunnerSandboxView(t *testing.T) {
	o, _, _ := newPhase3Test(t, func(c *config.Config) { c.Container.Enabled = true })
	report := runnerapi.SandboxReport{Problem: "docker info: no", Bubblewrap: true}
	fm, asked := reportingRunner(t, o, "rnr_view", func() (int, runnerapi.SandboxReport) { return 200, report }, sandboxRunnerFeatures...)
	if v := o.runnerSandboxView(fm.rc); v != nil {
		t.Fatalf("before the first answer: %+v", v)
	}
	waitUntil(t, "the first report", func() bool { return o.runnerSandboxView(fm.rc) != nil })
	want := model.RunnerSandbox{Problem: model.RunnerSandboxNoEngine, Detail: report.Problem, Bubblewrap: true}
	if v := o.runnerSandboxView(fm.rc); *v != want {
		t.Fatalf("view = %+v", v)
	}
	if n := asked.Load(); n != 1 {
		t.Errorf("asked %d times", n)
	}
	report = runnerapi.SandboxReport{Engine: "Docker version 29"}
	fm.rc.sandbox.mu.Lock()
	fm.rc.sandbox.at = time.Now().Add(-2 * runnerSandboxTTL)
	fm.rc.sandbox.mu.Unlock()
	waitUntil(t, "the newer report", func() bool { return o.runnerSandboxView(fm.rc).Engine == report.Engine })

	older := connectMachineRunner(t, o, "rnr_old", nil, sandboxRunnerFeatures[0])
	if v := o.runnerSandboxView(older.rc); v == nil || v.Problem != model.RunnerSandboxOldRunner {
		t.Errorf("older runner: %+v", v)
	}
}

// A pool passes over a runner that cannot isolate a sandboxed project's task.
func TestPoolPassesOverARunnerThatCannotIsolate(t *testing.T) {
	o, _, _ := newPhase3Test(t, func(c *config.Config) { c.Container.Enabled = true })
	ctx := context.Background()
	with, _ := reportingRunner(t, o, "rnr_with", reports(runnerapi.SandboxReport{Engine: "podman version 6"}), sandboxRunnerFeatures...)
	without, _ := reportingRunner(t, o, "rnr_without", reports(runnerapi.SandboxReport{Problem: "none"}), sandboxRunnerFeatures...)
	if o.cannotIsolate(ctx, with.rc) || !o.cannotIsolate(ctx, without.rc) {
		t.Error("the pool would take the wrong runner")
	}
}

// Settings › Health names each runner that sandboxed projects use.
func TestRunnerSandboxChecks(t *testing.T) {
	o, _, _ := newPhase3Test(t, func(c *config.Config) { c.Container.Enabled = true })
	ctx := context.Background()
	rec, err := o.st.CreateRunner(ctx, store.RunnerRecord{Name: "builder", TokenSHA256: "hash"})
	if err != nil {
		t.Fatal(err)
	}
	p, err := o.st.CreateProject(ctx, model.Project{Name: "remote", Path: t.TempDir(), RunnerID: rec.ID})
	if err != nil {
		t.Fatal(err)
	}
	if got := o.RunnerSandboxChecks(ctx); len(got) != 0 {
		t.Fatalf("without a sandboxed project: %+v", got)
	}
	if err := o.st.SetProjectSandbox(ctx, p.ID, true); err != nil {
		t.Fatal(err)
	}
	if got := o.RunnerSandboxChecks(ctx); len(got) != 1 || got[0].Status != health.Info || !strings.Contains(got[0].Summary, "not connected") {
		t.Fatalf("away: %+v", got)
	}
	fm, _ := reportingRunner(t, o, rec.ID, reports(runnerapi.SandboxReport{Problem: "docker info: no"}), sandboxRunnerFeatures...)
	if _, err := o.askRunnerSandbox(ctx, fm.rc); err != nil {
		t.Fatal(err)
	}
	got := o.RunnerSandboxChecks(ctx)
	if len(got) != 1 || got[0].Status != health.Fail || got[0].Detail != "docker info: no" || got[0].Fix == nil || got[0].Explain == "" {
		t.Fatalf("no engine: %+v", got)
	}
}

// The preview of a project's move asks its runner now, and stops the move
// where no task would start.
func TestSandboxEngineCheckOnARunner(t *testing.T) {
	for _, tc := range []struct {
		name       string
		containers bool
		connected  bool
		features   []string
		report     func() (int, runnerapi.SandboxReport)
		status     health.Status
		want       string
	}{
		{"an engine", true, true, sandboxRunnerFeatures, reports(runnerapi.SandboxReport{Engine: "podman version 6"}), health.OK, "podman version 6"},
		{"none", true, true, sandboxRunnerFeatures, reports(runnerapi.SandboxReport{Problem: "docker info: no"}), health.Fail, "no container engine answers"},
		{"no answer", true, true, sandboxRunnerFeatures, func() (int, runnerapi.SandboxReport) { return 500, runnerapi.SandboxReport{} }, health.Warn, "only when a task does"},
		{"older", true, true, sandboxRunnerFeatures[:1], reports(runnerapi.SandboxReport{}), health.Fail, "older Delta Agent"},
		{"away", true, false, nil, nil, health.Warn, "only when a task does"},
		{"containers off", false, false, nil, nil, health.Fail, "needs containers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, _, _ := newPhase3Test(t, func(c *config.Config) { c.Container.Enabled = tc.containers })
			if tc.connected {
				reportingRunner(t, o, "rnr_move", tc.report, tc.features...)
			}
			c := o.sandboxEngineCheck(context.Background(), &model.Project{ID: "prj_m", RunnerID: "rnr_move"})
			if c.Status != tc.status || !strings.Contains(c.Summary, tc.want) {
				t.Fatalf("check = %+v, want %s %q", c, tc.status, tc.want)
			}
			if (c.Status == health.Fail) != (c.Fix != nil) || c.Status == health.Fail && !strings.Contains(c.Explain, "cannot move") {
				t.Errorf("what to do = %+v, %q", c.Fix, c.Explain)
			}
		})
	}
}
