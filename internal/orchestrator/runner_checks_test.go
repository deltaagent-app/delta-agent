//go:build linux

package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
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
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// The checks of a runner's task run where this machine's isolation puts
// them. These tests connect a real runner (its own handler over a
// real tunnel, on this machine) and fake only what a test cannot have: a
// systemd user manager, the agent account and its ACLs, a container engine.

// runnerCheckTask connects runner box to o with its machine and stores a
// reviewed task of a project on it whose run worked in a worktree there.
// wrap, when set, fakes some of the runner's operations.
func runnerCheckTask(t *testing.T, o *Orchestrator, st *store.Store, id string, wrap func(http.Handler) http.Handler) (projectID string, run model.Run) {
	t.Helper()
	runnerID, _ := connectTestRunnerWith(t, o, "box", testRunnerOptions{wrap: wrap, facts: true})
	repo := newGitRepo(t)
	project, err := st.CreateProject(context.Background(), model.Project{
		Name: "remote", Path: t.TempDir(), RunnerID: runnerID, RunnerPath: repo,
	})
	if err != nil {
		t.Fatal(err)
	}
	return project.ID, runnerWorktreeTask(t, o, project.ID, runnerID, id, repo)
}

// runTaskChecks runs one check of taskID and waits for it to end.
func runTaskCheck(t *testing.T, o *Orchestrator, taskID, checkID string) model.CheckRun {
	t.Helper()
	if _, err := o.RunChecks(context.Background(), taskID, RunChecksInput{CheckID: checkID}); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	var out model.CheckRun
	waitChecks(t, o.st, taskID, func(rs []model.CheckRun) bool {
		for _, r := range rs {
			if r.CheckID == checkID && !r.Status.Pending() {
				out = r
				return true
			}
		}
		return false
	})
	return out
}

// A runner's check runs in a platform-check scope of the runner's own
// systemd user manager, with the task scope's limits and the command as
// written, as a check here does; a timeout leaves nothing of it running.
func TestRunnerCheckRunsInTaskScope(t *testing.T) {
	f := newFakeSystemdRun(t)
	// The runner finds systemd-run on its own PATH.
	t.Setenv("PATH", f.dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(envPlatformToken, "s3cret-token")
	dataDir := t.TempDir()
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Storage.DataDir = dataDir
		c.TaskScope.Enabled = boolp(true)
	})
	projectID, run := runnerCheckTask(t, o, st, "tsk_rscope", nil)
	command := `v=shell; echo "[${v}] $$"; pwd; exit 3`
	check := createCheck(t, o, projectID, "unit tests", command, testCheckTimeoutSeconds, false)

	r := runTaskCheck(t, o, run.TaskID, check.ID)
	if r.Status != model.CheckFailed || r.ExitCode == nil || *r.ExitCode != 3 ||
		!strings.Contains(r.Output, "[shell] ") || !strings.Contains(r.Output, run.WorktreePath) {
		t.Fatalf("check = %+v; want exit 3 with the command's output, in the runner's worktree", r)
	}
	ts := o.conf().TaskScope
	unit := checkScopeUnit(run.TaskID, r.ID)
	want := []string{"--user", "--scope", "--quiet", "--collect", "--expand-environment=no",
		"--slice", ts.Slice, "--unit", unit, "--description", checkScopeDescription(r)}
	for _, prop := range taskScopeProperties(ts, allSystemdRun) {
		want = append(want, "-p", prop)
	}
	want = append(want, "--", "/bin/sh", "-c", checkScopePrelude(ts.OOMScoreAdjust, nil), checkScopeName,
		"sh", "-c", command)
	if got := f.argv(t); !equalStrings(got, want) {
		t.Fatalf("systemd-run argv on the runner =\n%q\nwant\n%q", got, want)
	}
	if env := f.read(t, "env"); strings.Contains(env, "s3cret-token") || !strings.Contains(env, "XDG_RUNTIME_DIR=") {
		t.Fatalf("systemd-run's environment on the runner:\n%s", env)
	}
	if f.read(t, "probes") == "" {
		t.Error("the runner's systemd-run was not probed for --expand-environment")
	}

	pidFile := filepath.Join(t.TempDir(), "check.pid")
	slow := createCheck(t, o, projectID, "slow", "echo $$ > "+shellQuote(pidFile)+"; sleep 30", 1, false)
	r = runTaskCheck(t, o, run.TaskID, slow.ID)
	if r.Status != model.CheckTimeout || strings.Contains(r.Reason, "could not be stopped") {
		t.Fatalf("slow = %+v", r)
	}
	if got := f.argv(t); !containsString(got, checkScopeUnit(run.TaskID, r.ID)) {
		t.Fatalf("the slow check ran outside its scope: %q", got)
	}
	assertProcessGone(t, pidFile)
}

// The runner's own systemd-run is asked: one that refuses OOMPolicy= on a
// scope still runs the check there.
func TestRunnerCheckScopeWithoutOOMPolicy(t *testing.T) {
	f := newFakeSystemdRun(t)
	f.ubuntu2204(t)
	t.Setenv("PATH", f.dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	dataDir := t.TempDir()
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		c.Storage.DataDir = dataDir
		c.TaskScope.Enabled = boolp(true)
	})
	projectID, run := runnerCheckTask(t, o, st, "tsk_rold", nil)
	check := createCheck(t, o, projectID, "verify", "true", testCheckTimeoutSeconds, false)

	if r := runTaskCheck(t, o, run.TaskID, check.ID); r.Status != model.CheckPassed {
		t.Fatalf("check = %+v, want passed", r)
	}
	assertUbuntu2204Scope(t, f.argv(t))
}

// agentRunner fakes what a runner's agent user needs and a test cannot
// have: the account (sys/user), sudo, setfacl and getfacl (sys/lookpath),
// and the ACL commands (sys/exec), which it records. Every other operation
// is the real runner's.
type agentRunner struct {
	sudo string
	mu   sync.Mutex
	acl  []string
}

func (a *agentRunner) wrap(next http.Handler) http.Handler {
	mux := http.NewServeMux()
	body := func(r *http.Request) []byte {
		b, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(b))
		return b
	}
	mux.HandleFunc("POST "+runnerapi.PathSysUser, func(w http.ResponseWriter, r *http.Request) {
		var in runnerapi.UserRequest
		if runnerapi.Decode(w, r, &in) {
			if in.Name != "platform-agent" {
				runnerapi.WriteError(w, http.StatusNotFound, runnerapi.CodeNotFound, "unknown user "+in.Name)
				return
			}
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.UserResponse{UID: "4242", GID: "4242", Home: "/home/platform-agent"})
		}
	})
	mux.HandleFunc("POST "+runnerapi.PathSysLookPath, func(w http.ResponseWriter, r *http.Request) {
		var in runnerapi.LookPathRequest
		_ = json.Unmarshal(body(r), &in)
		switch in.Name {
		case "sudo":
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.LookPathResponse{Path: a.sudo, Dir: filepath.Dir(a.sudo)})
		case "setfacl", "getfacl":
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.LookPathResponse{Path: "/usr/bin/" + in.Name, Dir: "/usr/bin"})
		default:
			next.ServeHTTP(w, r)
		}
	})
	mux.HandleFunc("POST "+runnerapi.PathSysExec, func(w http.ResponseWriter, r *http.Request) {
		var in runnerapi.ExecRequest
		_ = json.Unmarshal(body(r), &in)
		if len(in.Argv) > 0 && (in.Argv[0] == "setfacl" || in.Argv[0] == "getfacl") {
			a.mu.Lock()
			a.acl = append(a.acl, strings.Join(in.Argv, " "))
			a.mu.Unlock()
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ExecResponse{})
			return
		}
		next.ServeHTTP(w, r)
	})
	mux.Handle("/", next)
	return mux
}

func (a *agentRunner) calls() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.acl...)
}

// With [agent_user] set a runner's check runs as the runner's agent user:
// the worktree is granted to the account there, a probe proves sudo starts
// its login shell, then the command runs through the same sudo line with
// only the runner's terminal and locale variables and PATH. A timeout is
// stopped by kill run as the account; a sudo that refuses fails the check,
// which never runs as the runner's own user instead.
func TestRunnerCheckRunsAsAgentUser(t *testing.T) {
	t.Setenv(envPlatformToken, "s3cret-token")
	t.Setenv("OPERATOR_API_KEY", "operator-secret")
	t.Setenv("LANG", "C.UTF-8")
	sudo := newFakeSudo(t)
	agent := &agentRunner{sudo: sudo.bin}
	o, st, _ := newPhase3Test(t, agentUserConfig(t.TempDir()))
	projectID, run := runnerCheckTask(t, o, st, "tsk_ragent", agent.wrap)
	envFile := filepath.Join(t.TempDir(), "check.env")
	check := createCheck(t, o, projectID, "env", "env > "+shellQuote(envFile)+"; pwd", testCheckTimeoutSeconds, false)

	r := runTaskCheck(t, o, run.TaskID, check.ID)
	if r.Status != model.CheckPassed || !strings.Contains(r.Output, run.WorktreePath) {
		t.Fatalf("check = %+v; want a pass in the runner's worktree", r)
	}
	calls := sudo.calls(t)
	prefix := "-n -u platform-agent -H --preserve-env=" + strings.Join(agentKeepEnv, ",") +
		" -- /bin/sh -lc " + agentCheckScript + " platform-check " + run.WorktreePath + " "
	if len(calls) < 2 || calls[0] != prefix+":" || !strings.HasPrefix(calls[1], prefix+"env > ") {
		t.Fatalf("sudo calls = %q; want the probe, then the check", calls)
	}
	raw, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("the command did not run: %v", err)
	}
	env := string(raw)
	if strings.Contains(env, "s3cret-token") || strings.Contains(env, "operator-secret") || strings.Contains(env, runnerTokenEnvName()) {
		t.Fatalf("the agent user's check saw the runner's other variables:\n%s", env)
	}
	if !strings.Contains(env, "LANG=C.UTF-8") || !strings.Contains(env, "HOME="+sudo.home) {
		t.Fatalf("the check lacks its locale or the account's HOME:\n%s", env)
	}
	granted := false
	for _, c := range agent.calls() {
		granted = granted || (strings.HasPrefix(c, "setfacl -R -m u:platform-agent:rwX") && strings.HasSuffix(c, " "+run.WorktreePath))
	}
	if !granted {
		t.Fatalf("the worktree was not granted to the agent user on the runner: %q", agent.calls())
	}

	pidFile := filepath.Join(t.TempDir(), "check.pid")
	slow := createCheck(t, o, projectID, "slow", "trap '' TERM; echo $$ > "+shellQuote(pidFile)+"; sleep 30 & wait", 1, false)
	r = runTaskCheck(t, o, run.TaskID, slow.ID)
	if r.Status != model.CheckTimeout || strings.Contains(r.Reason, "could not be stopped") {
		t.Fatalf("slow = %+v", r)
	}
	var term, kill bool
	for _, c := range sudo.calls(t) {
		term = term || strings.Contains(c, "platform-check-kill TERM")
		kill = kill || strings.Contains(c, "platform-check-kill KILL")
	}
	if !term || !kill {
		t.Fatalf("sudo calls = %q; want a TERM and a KILL pass as the agent user", sudo.calls(t))
	}
	assertProcessGone(t, pidFile)

	marker := filepath.Join(t.TempDir(), "ran")
	touch := createCheck(t, o, projectID, "touch", "touch "+shellQuote(marker), testCheckTimeoutSeconds, false)
	sudo.refuse(t, "refuse")
	r = runTaskCheck(t, o, run.TaskID, touch.ID)
	if r.Status != model.CheckError || !strings.Contains(r.Reason, "cannot start as the agent user on runner box") ||
		!strings.Contains(r.Reason, "a password is required") {
		t.Fatalf("refused = %+v", r)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the check ran although sudo refused")
	}
}

// runnerTokenEnvName is the variable a runner's token is read from.
func runnerTokenEnvName() string { return "DELTA_AGENT_RUNNER_TOKEN" }

// With task scopes on, a runner's agent-user check runs sudo inside the
// scope; systemd-run gets XDG_RUNTIME_DIR, the check never sees it.
func TestRunnerAgentCheckRunsInTaskScope(t *testing.T) {
	f := newFakeSystemdRun(t)
	t.Setenv("PATH", f.dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	sudo := newFakeSudo(t)
	agent := &agentRunner{sudo: sudo.bin}
	dataDir := t.TempDir()
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		agentUserConfig(dataDir)(c)
		c.TaskScope.Enabled = boolp(true)
	})
	projectID, run := runnerCheckTask(t, o, st, "tsk_rascope", agent.wrap)
	envFile := filepath.Join(t.TempDir(), "check.env")
	check := createCheck(t, o, projectID, "env", "env > "+shellQuote(envFile), testCheckTimeoutSeconds, false)

	r := runTaskCheck(t, o, run.TaskID, check.ID)
	if r.Status != model.CheckPassed {
		t.Fatalf("check = %+v", r)
	}
	argv := f.argv(t)
	sep := -1
	for i, a := range argv {
		if a == "--" {
			sep = i
			break
		}
	}
	ts := o.conf().TaskScope
	if sep < 0 || len(argv) < sep+6 || argv[sep+3] != checkScopePrelude(ts.OOMScoreAdjust, []string{"XDG_RUNTIME_DIR"}) ||
		argv[sep+5] != sudo.bin || !containsString(argv, checkScopeUnit(run.TaskID, r.ID)) {
		t.Fatalf("systemd-run argv = %q, want the prelude unsetting XDG_RUNTIME_DIR, then sudo", argv)
	}
	if !strings.Contains(f.read(t, "env"), "XDG_RUNTIME_DIR="+os.Getenv("XDG_RUNTIME_DIR")+"\n") {
		t.Errorf("systemd-run's environment lacks XDG_RUNTIME_DIR:\n%s", f.read(t, "env"))
	}
	raw, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatalf("the command did not run: %v", err)
	}
	if strings.Contains(string(raw), "XDG_RUNTIME_DIR") {
		t.Errorf("the check's environment holds XDG_RUNTIME_DIR:\n%s", raw)
	}
}

// With [container] on, a runner's check runs in a one-shot container like
// the task's on the runner: the image of the task's project there is made
// available first (its build on the timeline), the runner gets the check's
// container (name, labels, policy, variables by name), the container counts
// as live while the call runs, and the sweep removes a check container on
// the runner that no call runs. A container the runner cannot prepare
// fails the check with the reason.
func TestRunnerCheckRunsInContainer(t *testing.T) {
	o, _, _ := newPhase3Test(t, func(c *config.Config) {
		c.Container.Enabled = true
		c.Container.Network = config.ContainerNetworkAllowlist
	})
	fm := connectMachineRunner(t, o, "rnr_chk", nil, tunnel.FeatureReview, runnerapi.FeatureContainer, runnerapi.FeatureCheckIsolation)
	ctx := context.Background()
	repo := t.TempDir()
	project, err := o.st.CreateProject(ctx, model.Project{Name: "remote", Path: t.TempDir(), RunnerID: fm.id, RunnerPath: repo})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	task := model.Task{ID: "tsk_rctr", ProjectID: project.ID, Title: "t", Prompt: "p", RepoPath: repo,
		AgentKind: "claude", Status: model.TaskReview, RunnerID: fm.id, CreatedAt: now, UpdatedAt: now}
	if err := o.st.CreateTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if err := o.st.CreateRun(ctx, model.Run{ID: "run_rctr", TaskID: task.ID, Attempt: 1, HerdrSession: "runner:" + fm.id,
		AgentKind: "claude", Status: model.RunEnded, RunnerID: fm.id, StartedAt: now, LastActivityAt: now}); err != nil {
		t.Fatal(err)
	}
	var (
		mu      sync.Mutex
		images  []runnerapi.ContainerImageRequest
		checks  []runnerapi.CheckRunRequest
		live    []bool
		removed = make(chan runnerapi.ContainerRemoveRequest, 1)
		refuse  bool
	)
	fm.mux.HandleFunc("POST "+runnerapi.PathContainerImage, func(w http.ResponseWriter, r *http.Request) {
		var in runnerapi.ContainerImageRequest
		if runnerapi.Decode(w, r, &in) {
			mu.Lock()
			images = append(images, in)
			mu.Unlock()
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ContainerImageResponse{
				Status: "missing", Engine: "docker", Plan: runnerapi.ContainerPlan{Image: "platform-agent:1", Kind: "builtin"},
			})
		}
	})
	fm.mux.HandleFunc("POST "+runnerapi.PathCheckRun, func(w http.ResponseWriter, r *http.Request) {
		var in runnerapi.CheckRunRequest
		if !runnerapi.Decode(w, r, &in) {
			return
		}
		mu.Lock()
		checks = append(checks, in)
		live = append(live, in.Container != nil && o.checkContainerLive(in.Container.Name))
		no := refuse
		mu.Unlock()
		if no {
			runnerapi.WriteError(w, http.StatusConflict, runnerapi.CodeCheckStart, "docker: permission denied")
			return
		}
		code := 0
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.CheckRunResponse{Status: "passed", ExitCode: &code, Output: "ok"})
	})
	fm.mux.HandleFunc("POST "+runnerapi.PathContainerList, func(w http.ResponseWriter, r *http.Request) {
		var in runnerapi.ContainerListRequest
		if runnerapi.Decode(w, r, &in) {
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ContainerListResponse{
				Names: []string{checkContainerName("chr_left"), checkContainerName("chr_live")}, Gateways: []string{},
			})
		}
	})
	fm.mux.HandleFunc("POST "+runnerapi.PathContainerRemove, func(w http.ResponseWriter, r *http.Request) {
		var in runnerapi.ContainerRemoveRequest
		if runnerapi.Decode(w, r, &in) {
			removed <- in
			runnerapi.WriteJSON(w, http.StatusOK, struct{}{})
		}
	})
	check := createCheck(t, o, project.ID, "unit", "make test", testCheckTimeoutSeconds, false)

	r := runTaskCheck(t, o, task.ID, check.ID)
	if r.Status != model.CheckPassed || r.Output != "ok" {
		t.Fatalf("check = %+v", r)
	}
	mu.Lock()
	if len(images) != 2 || !images[0].Check || images[1].Check || images[0].Image.ProjectDir != repo {
		t.Fatalf("image requests = %+v; want a check, then a build of the project's image from its checkout", images)
	}
	if len(checks) != 1 || checks[0].Container == nil || len(checks[0].Argv) != 0 || !live[0] {
		t.Fatalf("check requests = %+v (live %v); want one container check, live while it ran", checks, live)
	}
	c := *checks[0].Container
	mu.Unlock()
	if c.Name != checkContainerName(r.ID) || c.Labels["dev.platform.check_run"] != r.ID || c.Labels["dev.platform.runner"] != fm.id ||
		c.Labels[containerLabelInstance] != containerInstance(o.conf().Storage.DataDir) {
		t.Fatalf("container = %+v", c)
	}
	if c.Policy.Network != config.ContainerNetworkAllowlist || !within(c.Policy.Home, fm.m.DataDir) || c.Policy.Memory == "" ||
		c.Image.ProjectDir != repo || !containsString(c.Env, "TERM") {
		t.Fatalf("container policy, image or variables = %+v", c)
	}
	if o.checkContainerLive(c.Name) {
		t.Fatal("the check's container still counts as live after its check")
	}
	if p := runnerEvent(t, o, task.ID, "container.image_build"); p == nil || p["runtime"] != "docker" || p["image"] != "platform-agent:1" {
		t.Fatalf("container.image_build = %v", p)
	}

	o.trackCheckContainer(checkContainerName("chr_live"))
	o.sweepRunnerContainersOn(ctx, fm.host)
	select {
	case in := <-removed:
		if len(in.Names) != 1 || in.Names[0] != checkContainerName("chr_left") {
			t.Fatalf("sweep removed %+v; want only the check container no call runs", in.Names)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the sweep left a stray check container on the runner")
	}

	mu.Lock()
	refuse = true
	mu.Unlock()
	r = runTaskCheck(t, o, task.ID, check.ID)
	if r.Status != model.CheckError || !strings.Contains(r.Reason, "cannot start in a container on runner rnr_chk: docker: permission denied") ||
		!strings.Contains(r.Reason, "checks never run on the host") {
		t.Fatalf("refused = %+v", r)
	}
}
