//go:build unix

package orchestrator

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/model"
)

// checkEngine is a docker stand-in for checks: it logs every call to
// <dir>/calls and prints <dir>/ps for `ps`. A `run` writes its argv to
// <dir>/run.argv and its environment to <dir>/run.env, then runs its last
// argument (the check's command) with sh -c, as the container would.
type checkEngine struct {
	dir string
	bin string
}

func newCheckEngine(t *testing.T) *checkEngine {
	t.Helper()
	dir := t.TempDir()
	bin := filepath.Join(dir, "docker")
	q := func(name string) string { return shellQuote(filepath.Join(dir, name)) }
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" >>" + q("calls") + "\n" +
		"case \"$1\" in\n" +
		"  ps) cat " + q("ps") + " 2>/dev/null;;\n" +
		"  run) printf '%s\\n' \"$@\" >" + q("run.argv") + "\n" +
		"    env >" + q("run.env") + "\n" +
		"    for a; do last=$a; done\n" +
		"    exec /bin/sh -c \"$last\";;\n" +
		"esac\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return &checkEngine{dir: dir, bin: bin}
}

func (e *checkEngine) read(t *testing.T, name string) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(e.dir, name))
	return string(b)
}

// checkContainerSetup is an orchestrator with [container] on and a stopped
// task of a project in a git repository, with one run.
func checkContainerSetup(t *testing.T, eng *checkEngine) (*Orchestrator, string, string, string) {
	t.Helper()
	if eng != nil {
		stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: eng.bin}, nil)
	}
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, _ := newPhase3Test(t, containerConfig(t, dataDir))
	project := createCheckProject(t, st)
	ctx := context.Background()
	if err := st.CreateTask(ctx, model.Task{ID: "tsk_cc", ProjectID: project, Title: "cc", Prompt: "p",
		RepoPath: repo, AgentKind: "claude", Status: model.TaskStopped}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := st.CreateRun(ctx, model.Run{ID: "run_cc", TaskID: "tsk_cc", Attempt: 1, HerdrSession: "s",
		AgentKind: "claude", Status: model.RunEnded, StartedAt: now, LastActivityAt: now, EndedAt: &now}); err != nil {
		t.Fatal(err)
	}
	return o, project, repo, dataDir
}

// With [container] on, a check runs in a one-shot container like the
// task's: the workspace and git directory mounted at their own paths
// (hooks and config read-only), the container home as $HOME, the task
// scope's limits, no terminal, variables by name and never DELTA_AGENT_TOKEN.
// The exit code and output are the command's, and the container is
// removed when the check ends.
func TestChecksRunInContainer(t *testing.T) {
	t.Setenv(envPlatformToken, "s3cret-token")
	eng := newCheckEngine(t)
	o, project, repo, dataDir := checkContainerSetup(t, eng)
	createCheck(t, o, project, "verify", "echo boom; exit 3", testCheckTimeoutSeconds, true)

	if _, err := o.RunChecks(context.Background(), "tsk_cc", RunChecksInput{}); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	runs := waitChecks(t, o.st, "tsk_cc", allStatus(model.CheckFailed, 1))
	if runs[0].ExitCode == nil || *runs[0].ExitCode != 3 || !strings.Contains(runs[0].Output, "boom") {
		t.Fatalf("result = %+v, want exit 3 with the command's output", runs[0])
	}
	name := "platform-check-" + runs[0].ID
	argv := strings.Split(strings.TrimSpace(eng.read(t, "run.argv")), "\n")
	line := strings.Join(argv, " ")
	home := filepath.Join(dataDir, "container-home")
	gitDir := filepath.Join(repo, ".git")
	for _, want := range []string{
		"run --rm --init --name " + name + " ",
		"--label " + containerLabelInstance + "=" + container.Instance(dataDir),
		"--label dev.platform.check_run=" + runs[0].ID,
		"--label dev.platform.task=tsk_cc",
		"--security-opt no-new-privileges --cap-drop ALL",
		"--user ",
		"--memory 6G --memory-reservation 4G --memory-swap 7516192768",
		"--workdir " + repo,
		"--env HOME=" + home,
		"--env TERM ",
		"--mount type=bind,source=" + repo + ",target=" + repo,
		"--mount type=bind,source=" + filepath.Join(gitDir, "hooks") + ",target=" + filepath.Join(gitDir, "hooks") + ",readonly",
		"--mount type=bind,source=" + filepath.Join(gitDir, "config") + ",target=" + filepath.Join(gitDir, "config") + ",readonly",
		"--mount type=bind,source=" + home + ",target=" + home,
	} {
		if !strings.Contains(line, want) {
			t.Errorf("engine argv lacks %q:\n%s", want, line)
		}
	}
	tail := []string{container.BuiltinImage(), "/bin/sh", "-c", "echo boom; exit 3"}
	if len(argv) < len(tail) || strings.Join(argv[len(argv)-len(tail):], "\x00") != strings.Join(tail, "\x00") {
		t.Errorf("engine argv ends %q, want %q", argv, tail)
	}
	if containsString(argv, "-t") || containsString(argv, "-i") {
		t.Errorf("check container has a terminal or stdin: %s", line)
	}
	if strings.Contains(line, envPlatformToken) || strings.Contains(line, "s3cret") {
		t.Errorf("the token reached the engine's command line: %s", line)
	}
	if env := eng.read(t, "run.env"); strings.Contains(env, envPlatformToken+"=") {
		t.Errorf("the engine got DELTA_AGENT_TOKEN in its environment")
	}
	calls := eng.read(t, "calls")
	if !strings.Contains(calls, "image inspect") {
		t.Errorf("the image was not checked before the run:\n%s", calls)
	}
	if !strings.Contains(calls, "rm -f "+name+"\n") {
		t.Errorf("the check's container was not removed:\n%s", calls)
	}
	if o.checkContainerLive(name) {
		t.Errorf("%s still counted live after its check ended", name)
	}
}

// A check that cannot start in its container fails with the reason; the
// command never runs on the host instead.
func TestCheckInContainerFailsWithoutRuntime(t *testing.T) {
	stubContainerRuntime(t, container.Runtime{}, errors.New("no container runtime found"))
	o, project, repo, _ := checkContainerSetup(t, nil)
	marker := filepath.Join(repo, "ran-on-host")
	createCheck(t, o, project, "verify", "touch "+shellQuote(marker), testCheckTimeoutSeconds, true)

	if _, err := o.RunChecks(context.Background(), "tsk_cc", RunChecksInput{}); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	runs := waitChecks(t, o.st, "tsk_cc", allStatus(model.CheckError, 1))
	for _, want := range []string{"container", "no container runtime found", "never run on the host"} {
		if !strings.Contains(runs[0].Reason, want) {
			t.Errorf("reason %q lacks %q", runs[0].Reason, want)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the check ran on the host")
	}
}

// A check whose workspace would show the container Delta Agent's own state
// fails instead of running anywhere.
func TestCheckInContainerRefusesWorkspaceHoldingState(t *testing.T) {
	eng := newCheckEngine(t)
	o, project, repo, _ := checkContainerSetup(t, eng)
	cfg := *o.conf()
	cfg.Storage.DataDir = filepath.Join(repo, "state")
	o.cfg.Store(&cfg)
	createCheck(t, o, project, "verify", "true", testCheckTimeoutSeconds, true)

	if _, err := o.RunChecks(context.Background(), "tsk_cc", RunChecksInput{}); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	runs := waitChecks(t, o.st, "tsk_cc", allStatus(model.CheckError, 1))
	if !strings.Contains(runs[0].Reason, "contains the server's state") {
		t.Errorf("reason = %q", runs[0].Reason)
	}
	if strings.Contains(eng.read(t, "calls"), "run ") {
		t.Errorf("a container was started:\n%s", eng.read(t, "calls"))
	}
}

// A check that times out in its container is stopped and its container
// removed: killing the engine's client alone would leave it running.
func TestCheckInContainerTimeoutRemovesContainer(t *testing.T) {
	eng := newCheckEngine(t)
	o, project, _, _ := checkContainerSetup(t, eng)
	createCheck(t, o, project, "slow", "sleep 30", 1, true)

	start := time.Now()
	if _, err := o.RunChecks(context.Background(), "tsk_cc", RunChecksInput{}); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	runs := waitChecks(t, o.st, "tsk_cc", allStatus(model.CheckTimeout, 1))
	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("timeout took %s", elapsed)
	}
	if calls := eng.read(t, "calls"); !strings.Contains(calls, "rm -f platform-check-"+runs[0].ID+"\n") {
		t.Errorf("the timed-out check's container was not removed:\n%s", calls)
	}
}

// The sweep removes check containers no check of this process is running
// (a crash left them) and keeps a live one; a check container is never
// taken for a run's.
func TestSweepContainersRemovesStrayCheckContainers(t *testing.T) {
	eng := newCheckEngine(t)
	o, _, _, _ := checkContainerSetup(t, eng)
	live := checkContainerName("ckr_live")
	o.ctr.mu.Lock()
	o.ctr.checks = map[string]struct{}{live: {}}
	o.ctr.mu.Unlock()
	if err := os.WriteFile(filepath.Join(eng.dir, "ps"),
		[]byte(live+"\nplatform-check-ckr_gone\nplatform-run_cc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	o.sweepContainers(context.Background())

	// An engine in a VM is asked for its gateway volumes after this.
	var removed []string
	for _, call := range strings.Split(strings.TrimSpace(eng.read(t, "calls")), "\n") {
		if strings.HasPrefix(call, "rm ") {
			removed = append(removed, call)
		}
	}
	if !slices.Equal(removed, []string{"rm -f platform-check-ckr_gone platform-run_cc"}) {
		t.Fatalf("sweep removed %q", removed)
	}
}
