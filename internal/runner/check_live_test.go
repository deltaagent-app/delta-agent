//go:build unix

package runner

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// TestLiveRunnerCheckContainer runs a project check in a one-shot container
// on this machine as a runner does, on the allowlist network
// behind the shared gateway: a check that exits, then one that times out
// and one the server cancels while its container runs. Neither may leave
// its container behind. It runs only when CONTAINER_LIVE names the engine
// and the built-in image is already built (`delta-agent container build`):
//
//	CONTAINER_LIVE=docker go test -run TestLiveRunnerCheckContainer ./internal/runner
func TestLiveRunnerCheckContainer(t *testing.T) {
	engine := os.Getenv("CONTAINER_LIVE")
	if engine == "" {
		t.Skip("set CONTAINER_LIVE=docker or podman to run real containers")
	}
	data, err := os.MkdirTemp("", "rnr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(data) })
	r := &Runner{
		opts:  Options{ServerURL: "http://127.0.0.1:1", DataDir: data},
		log:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		guard: testGuard(t),
	}
	t.Cleanup(r.closeGateways)
	repo := filepath.Join(data, "..", filepath.Base(data)+"-repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(repo) })
	if out, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v %s", err, out)
	}
	policy := runnerapi.ContainerPolicy{
		Runtime: engine, Home: filepath.Join(data, "container-home"), Network: "allowlist",
		Instance: "live-check", AgentKinds: []string{"claude"}, Memory: "1g",
	}
	rt, err := r.engine(context.Background(), policy)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := container.ImageExists(context.Background(), rt, container.BuiltinImage()); err != nil || !ok {
		t.Skipf("the built-in image %s is not built (%v); build it first (delta-agent container build)", container.BuiltinImage(), err)
	}
	box := func(name string) *runnerapi.CheckContainer {
		return &runnerapi.CheckContainer{
			Policy: policy, Name: name, Env: []string{"TERM"},
			Labels: map[string]string{containerLabelInstance: "live-check", "dev.platform.check_run": strings.TrimPrefix(name, "platform-check-")},
		}
	}
	exists := func(name string) bool {
		out, err := exec.Command(rt.Binary, "ps", "-a", "--filter", "name=^"+name+"$", "--format", "{{.Names}}").Output()
		if err != nil {
			t.Fatalf("%s ps: %v", rt.Binary, err)
		}
		return strings.TrimSpace(string(out)) == name
	}
	waitFor := func(name string, want bool) bool {
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
			if exists(name) == want {
				return true
			}
		}
		return false
	}

	// A check that exits: its status, output and exit code, in the
	// checkout, as this user.
	out := runCheck(t, context.Background(), r, runnerapi.CheckRunRequest{
		Dir: repo, Command: `pwd; id -u; test -n "$TERM" || echo no-term; exit 3`, TimeoutMS: 120_000,
		Container: box("platform-check-live_exit"),
	})
	if out.Status != string(model.CheckFailed) || out.ExitCode == nil || *out.ExitCode != 3 ||
		!strings.Contains(out.Output, repo) || !strings.Contains(out.Output, "\n"+strconv.Itoa(os.Getuid())+"\n") {
		t.Fatalf("check = %+v", out)
	}
	if exists("platform-check-live_exit") {
		t.Fatal("the check's container outlived its exit")
	}

	// A timeout and a cancel each stop a check whose container runs, and
	// remove the container.
	for _, tc := range []struct {
		name   string
		cancel bool
		want   model.CheckRunStatus
	}{
		{"platform-check-live_timeout", false, model.CheckTimeout},
		{"platform-check-live_cancel", true, model.CheckCancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			timeout := int64(120_000)
			if !tc.cancel {
				timeout = 8_000
			}
			done := make(chan runnerapi.CheckRunResponse, 1)
			go func() {
				done <- runCheck(t, ctx, r, runnerapi.CheckRunRequest{
					Dir: repo, Command: "trap '' TERM; sleep 600", TimeoutMS: timeout, Container: box(tc.name),
				})
			}()
			if !waitFor(tc.name, true) {
				t.Fatal("the check's container did not start")
			}
			if tc.cancel {
				cancel()
			}
			var res runnerapi.CheckRunResponse
			select {
			case res = <-done:
			case <-time.After(60 * time.Second):
				t.Fatal("the check did not end")
			}
			if res.Status != string(tc.want) || strings.Contains(res.Reason, "could not be stopped") {
				t.Fatalf("check = %+v", res)
			}
			if exists(tc.name) {
				t.Fatalf("container %s is still there after the check ended", tc.name)
			}
		})
	}
}
