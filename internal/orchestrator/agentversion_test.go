package orchestrator

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// A run records its agent CLI's version and where it falls in the tested
// range; a version outside the range is said once in the conversation, and
// a later run of the task on the same version says nothing again.
func TestRecordAgentVersion(t *testing.T) {
	o, f := setupOrchestrator(t, "claude")
	f.out["claude --version"] = "2.9.1 (Claude Code)\n"
	ctx := context.Background()

	const taskID = "tsk_version"
	createTestTask(t, o.st, taskID, model.TaskRunning)
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	first := model.Run{ID: "run_v1", TaskID: taskID, Attempt: 1, HerdrSession: "platform", AgentKind: "claude",
		Status: model.RunRunning, StartedAt: now, LastActivityAt: now}
	if err := o.st.CreateRun(ctx, first); err != nil {
		t.Fatal(err)
	}
	o.recordAgentVersion(ctx, *task, first)

	got, err := o.st.GetRun(ctx, first.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.AgentVersion != "2.9.1" || got.AgentCompat != agentcheck.CompatNew {
		t.Fatalf("run version = %q (%q), want 2.9.1 (new)", got.AgentVersion, got.AgentCompat)
	}
	conv, _, _ := o.st.ListMessages(ctx, first.ID, 0, 100)
	if len(conv) != 1 || conv[0].Kind != model.KindStatus || conv[0].ContentMsg == nil ||
		!strings.Contains(conv[0].Content, "Claude Code 2.9.1 is newer than the versions Delta Agent was tested with (2.1.0–2.1.x)") {
		t.Fatalf("conversation = %+v, want one line about the untested version", conv)
	}

	// A retry on the same version: recorded, not said again.
	second := first
	second.ID, second.Attempt = "run_v2", 2
	if err := o.st.CreateRun(ctx, second); err != nil {
		t.Fatal(err)
	}
	o.recordAgentVersion(ctx, *task, second)
	if got, _ := o.st.GetRun(ctx, second.ID); got.AgentVersion != "2.9.1" {
		t.Fatalf("second run version = %q", got.AgentVersion)
	}
	if conv, _, _ := o.st.ListMessages(ctx, second.ID, 0, 100); len(conv) != 0 {
		t.Fatalf("second run conversation = %+v, want nothing new", conv)
	}
	// The probe ran once: the binary did not change.
	if n := f.count(); n != 1 {
		t.Errorf("ran %d commands, want one --version", n)
	}
}

// A version Delta Agent supports writes no line; one older than supported
// names the update command.
func TestAgentVersionLine(t *testing.T) {
	if line := agentVersionLine("claude", "2.1.346", agentcheck.CompatOK); line.text != "" {
		t.Errorf("ok version wrote %q", line.text)
	}
	old := agentVersionLine("codex", "0.160.0", agentcheck.CompatOld)
	if !strings.Contains(old.text, "Codex 0.160.0 is older than Delta Agent supports (0.170.0 or later)") ||
		!strings.Contains(old.text, "npm install -g @openai/codex") || old.msg == nil {
		t.Errorf("old version line = %q", old.text)
	}
	// OpenCode 1.x came from npm's opencode-ai, whose link the update frees.
	oc := agentVersionLine("opencode", "1.19.6", agentcheck.CompatOld)
	if !strings.Contains(oc.text, "Update it: npm uninstall -g opencode-ai && npm install -g @opencode/cli") {
		t.Errorf("old OpenCode line = %q", oc.text)
	}
}

// A run on a runner records the version the runner announced; a custom
// agent and a kind without a range are not asked.
func TestAgentCLIVersionSources(t *testing.T) {
	o, f := setupOrchestrator(t, "claude")
	ctx := context.Background()
	o.runnersMu.Lock()
	o.runnerConns["rnr_1"] = &runnerConn{id: "rnr_1", hello: tunnel.Hello{AgentVersions: map[string]string{"codex": "0.177.3"}}}
	o.runnersMu.Unlock()
	// Not a real connection: it is taken away before Close would end it.
	t.Cleanup(func() {
		o.runnersMu.Lock()
		delete(o.runnerConns, "rnr_1")
		o.runnersMu.Unlock()
	})
	if v, err := o.agentCLIVersion(ctx, "codex", "rnr_1"); err != nil || v != "0.177.3" {
		t.Errorf("runner codex version = (%q, %v)", v, err)
	}
	if _, err := o.agentCLIVersion(ctx, "claude", "rnr_1"); !errors.Is(err, errNoAgentVersion) {
		t.Errorf("runner claude version err = %v, want errNoAgentVersion", err)
	}
	if _, err := o.agentCLIVersion(ctx, "aider", ""); !errors.Is(err, errNoAgentVersion) {
		t.Errorf("unknown kind err = %v", err)
	}
	if f.count() != 0 {
		t.Errorf("ran %d commands on this machine", f.count())
	}
}

// Settings › Agent platforms shows a version once a probe read it, with the
// tested range, and never waits for one.
func TestAgentPlatformsShowVersion(t *testing.T) {
	o, _ := setupOrchestrator(t, "claude", "codex")
	byKind := func() map[string]model.AgentPlatform {
		out := map[string]model.AgentPlatform{}
		for _, p := range o.AgentPlatforms() {
			out[p.Kind] = p
		}
		return out
	}
	ctx := context.Background()
	if _, err := o.agentCLIVersion(ctx, "claude", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := o.agentCLIVersion(ctx, "codex", ""); err != nil {
		t.Fatal(err)
	}
	got := byKind()
	if c := got["claude"]; c.Version != "2.1.346" || c.Compat != agentcheck.CompatOK || c.Tested == nil || c.Tested.Min != "2.1.0" {
		t.Errorf("claude = %+v", c)
	}
	if c := got["codex"]; c.Version != "0.160.0" || c.Compat != agentcheck.CompatOld {
		t.Errorf("codex = %+v", c)
	}
	if c := got["opencode"]; c.Version != "" || c.Compat != "" || c.Tested == nil {
		t.Errorf("opencode (not installed) = %+v", c)
	}
}

// Callers asking at once share one probe; a failure is remembered for a
// while, then asked again; a caller that gives up does not poison the
// entry.
func TestAgentVersionCache(t *testing.T) {
	var c agentVersionCache
	var calls atomic.Int32
	release := make(chan struct{})
	probe := func(context.Context) (string, error) {
		calls.Add(1)
		<-release
		return "1.2.3", nil
	}
	ctx := context.Background()
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if v, err := c.get(ctx, "k", probe); v != "1.2.3" || err != nil {
				t.Errorf("get = (%q, %v)", v, err)
			}
		}()
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Errorf("probed %d times, want once", calls.Load())
	}
	if v, ok := c.peek("k"); !ok || v != "1.2.3" {
		t.Errorf("peek = (%q, %v)", v, ok)
	}

	failing := func(context.Context) (string, error) { calls.Add(1); return "", errors.New("exit status 1") }
	calls.Store(0)
	for range 2 {
		if _, err := c.get(ctx, "bad", failing); err == nil {
			t.Fatal("want the probe's error")
		}
	}
	if calls.Load() != 1 {
		t.Errorf("a failure was asked again %d times within the retry window", calls.Load()-1)
	}
	c.mu.Lock()
	c.entries["bad"].failedAt = time.Now().Add(-agentVersionRetry)
	c.mu.Unlock()
	if _, err := c.get(ctx, "bad", failing); err == nil || calls.Load() != 2 {
		t.Errorf("after the retry window: err %v, calls %d", err, calls.Load())
	}

	// Callers that arrive while a failing probe ends read its failure under
	// the cache's lock (go test -race).
	block := make(chan struct{})
	slowFail := func(context.Context) (string, error) { <-block; return "", errors.New("exit status 2") }
	var failers sync.WaitGroup
	for range 4 {
		failers.Add(1)
		go func() {
			defer failers.Done()
			for range 50 {
				if _, err := c.get(ctx, "bad2", slowFail); err == nil {
					t.Error("want the probe's error")
					return
				}
			}
		}()
	}
	time.Sleep(10 * time.Millisecond)
	close(block)
	failers.Wait()

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	gaveUp := func(ctx context.Context) (string, error) { return "", ctx.Err() }
	if _, err := c.get(cancelled, "slow", gaveUp); err == nil {
		t.Fatal("want the context's error")
	}
	if v, err := c.get(ctx, "slow", probe); err != nil || v != "1.2.3" {
		t.Errorf("after a caller gave up: (%q, %v)", v, err)
	}
}

// A screen capture never carries a secret styling split into pieces: when
// the plain text held one, the styled screen is the masked plain text.
func TestCaptureMasked(t *testing.T) {
	mask := func(s string) string { return strings.ReplaceAll(s, "hunter2", "[secret]") }

	// The secret is drawn in two colours: no mask matches the raw screen.
	split := "token: \x1b[31mhunter\x1b[32m2\x1b[0m\r\nready"
	screen, plain := captureMasked(mask, split)
	if strings.Contains(screen, "hunter") || strings.Contains(plain, "hunter") {
		t.Fatalf("secret left in capture: screen %q plain %q", screen, plain)
	}
	if screen != plain {
		t.Errorf("screen = %q, want the masked plain text %q", screen, plain)
	}

	// Without a secret the styling stays.
	styled := "\x1b[1mAllow this command?\x1b[0m"
	screen, plain = captureMasked(mask, styled)
	if screen != styled || plain != "Allow this command?" {
		t.Errorf("screen %q plain %q", screen, plain)
	}
}

func TestRunnerContainerAgentVersion(t *testing.T) {
	o, _ := setupOrchestrator(t, "claude")
	withSetupConfig(o, func(c *config.Config) {
		c.Container.Enabled = true
		c.Container.Runtime = "docker"
	})
	run := model.Run{ID: "run_image", AgentKind: "claude", RunnerID: "rnr_box"}
	calls := 0
	connectFakeRunnerAPI(t, o, run.RunnerID, "/home/runner", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var in runnerapi.AgentVersionsRequest
		if r.URL.Path != runnerapi.PathAgentVersions || !runnerapi.Decode(w, r, &in) ||
			in.Kind != "claude" || in.Container != "platform-run_image" || in.Runtime != "docker" {
			t.Errorf("wrong probe %s %+v", r.URL.Path, in)
		}
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.AgentVersionsResponse{Versions: map[string]string{"claude": "2.1.30"}})
	}))
	rc := o.runnerConn(run.RunnerID)
	rc.hello.AgentVersions = map[string]string{"claude": "9.9.9"}
	for _, features := range [][]string{nil, {runnerapi.FeatureAgentVersions}} {
		rc.hello.Features = features
		if v, err := o.agentVersionForRun(t.Context(), run); !errors.Is(err, errNoAgentVersion) || v != "" || calls != 0 {
			t.Fatalf("host-only runner %v returned %q, %v (%d calls)", features, v, err, calls)
		}
	}
	rc.hello.Features = append(rc.hello.Features, runnerapi.FeatureAgentContainerVersion)
	if v, err := o.agentVersionForRun(t.Context(), run); err != nil || v != "2.1.30" || calls != 1 {
		t.Fatalf("image probe returned %q, %v (%d calls)", v, err, calls)
	}
}
