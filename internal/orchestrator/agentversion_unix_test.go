//go:build unix

package orchestrator

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentcheck"
	"deltaagent.app/delta-agent/internal/model"
)

// Replace a CLI behind the real runner's handler without reconnecting.
// The second run must see the upgrade before Settings asks again. A
// subsequent failed probe cannot resurrect the hello version.
func TestRunnerAgentVersionUpgrade(t *testing.T) {
	o, f := setupOrchestrator(t, "claude")
	ctx := t.Context()
	install := func(version string) {
		t.Helper()
		path := filepath.Join(os.Getenv("PATH"), "claude")
		if err := os.WriteFile(path, []byte("#!/bin/sh\necho "+version+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	install("2.1.346")
	id, _ := connectTestRunner(t, o, "versions", nil)
	rc := o.runnerConn(id)
	const taskID = "tsk_upgrade"
	createTestTask(t, o.st, taskID, model.TaskRunning)
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	for i, tc := range []struct{ version, compat string }{
		{"2.1.346", agentcheck.CompatOK}, {"2.9.1", agentcheck.CompatNew}, {"", ""},
	} {
		install(tc.version)
		run := model.Run{ID: "run_upgrade" + strconv.Itoa(i), TaskID: taskID, Attempt: i + 1, HerdrSession: "runner", AgentKind: "claude", RunnerID: id}
		if err := o.st.CreateRun(ctx, run); err != nil {
			t.Fatal(err)
		}
		o.recordAgentVersion(ctx, *task, run)
		got, err := o.st.GetRun(ctx, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.AgentCompat != tc.compat || got.AgentVersion != tc.version {
			t.Errorf("probe %q recorded %q (%q)", tc.version, got.AgentVersion, got.AgentCompat)
		}
		versions, err := o.RunnerAgentVersions(ctx, id)
		if err != nil || versions["claude"] != tc.version {
			t.Errorf("Settings: %v, %v, want %q", versions, err, tc.version)
		}
	}
	if f.count() != 0 || rc.hello.AgentVersions["claude"] != "2.1.346" {
		t.Fatal("read a local CLI or mutated the connection hello")
	}
}

// versionEngine gives the default image a replaceable ID, like a rebuild
// under the same tag. An empty ID stands for a missing image.
func versionEngine(t *testing.T, id string) *fakeEngine {
	t.Helper()
	eng := vmEngine(t)
	script := `#!/bin/sh
cd "` + eng.dir + `"
echo "$*" >>calls
case "$1" in
 image) cat id ;;
 container) echo project ;;
 run) case "$*" in
   *"project claude --version") echo "2.1.30" ;;
   *"first claude --version") echo "2.1.346 (Claude Code)" ;;
   *"second claude --version") echo "2.9.0 (Claude Code)" ;;
   *"codex --version") echo "codex-cli 0.175.0" ;;
   *"opencode --version") exit 1 ;;
   *"agy --version") echo "1.6.1" ;;
   *) exit 2 ;;
 esac ;;
 *) exit 3 ;;
esac
`
	if err := os.WriteFile(eng.bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(eng.dir, "id"), []byte(id), 0o600); err != nil {
		t.Fatal(err)
	}
	return eng
}

func TestContainerVersionsBeforeFirstRun(t *testing.T) {
	eng := versionEngine(t, "")
	o, _, _ := newPhase3Test(t, allowlistConfig(t, t.TempDir()))
	wait := func() {
		t.Helper()
		for until := time.Now().Add(5 * time.Second); time.Now().Before(until); {
			o.agentVersions.mu.Lock()
			busy := o.agentVersions.inspecting
			o.agentVersions.mu.Unlock()
			if !busy {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Fatal("version probes did not finish")
	}
	o.WarmAgentVersions(t.Context())
	wait()
	if calls := eng.calls(t); len(calls) != 1 || !strings.HasPrefix(calls[0], "image inspect ") {
		t.Fatalf("missing image should only be inspected: %q", calls)
	}
	for _, image := range []struct{ id, version, compat string }{
		{"first", "2.1.346", agentcheck.CompatOK}, {"second", "2.9.0", agentcheck.CompatNew},
	} {
		if err := os.WriteFile(filepath.Join(eng.dir, "id"), []byte(image.id), 0o600); err != nil {
			t.Fatal(err)
		}
		o.agentVersions.mu.Lock()
		o.agentVersions.inspectedAt = time.Time{}
		o.agentVersions.mu.Unlock()
		// A start just before an inspection is due must neither reset the
		// interval nor replace the Settings image with the project's.
		if image.id == "second" {
			v, err := o.agentVersionForRun(t.Context(), model.Run{ID: "run_image", AgentKind: "claude"})
			if err != nil || v != "2.1.30" || o.cachedAgentVersion("claude") != "2.1.346" {
				t.Fatalf("project image got %q, %v, Settings %q", v, err, o.cachedAgentVersion("claude"))
			}
		}
		o.AgentPlatforms()
		wait()
		for _, p := range o.AgentPlatforms() {
			if !p.Container || p.Tested == nil {
				t.Errorf("missing image source or range: %+v", p)
			}
			switch p.Kind {
			case "claude":
				if p.Version != image.version || p.Compat != image.compat {
					t.Errorf("claude: %+v", p)
				}
			case "codex":
				if p.Version != "0.175.0" {
					t.Errorf("codex: %+v", p)
				}
			case "opencode":
				if p.Version != "" {
					t.Errorf("failed probe: %+v", p)
				}
			case "agy":
				if p.Version != "1.6.1" {
					t.Errorf("agy: %+v", p)
				}
			}
		}
		o.WarmAgentVersions(t.Context())
		wait()
		runs := callsWith(eng.calls(t), "run ", "--pull=never "+image.id+" ")
		if len(runs) != 4 {
			t.Fatalf("want one probe per CLI and image, got %q", runs)
		}
		for _, call := range runs {
			if strings.Contains(call, "--mount") || !strings.Contains(call, "--network none") {
				t.Errorf("unexpected access: %s", call)
			}
		}
	}
}
