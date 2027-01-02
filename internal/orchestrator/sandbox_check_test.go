//go:build unix

package orchestrator

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/taskhome"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// boxArgs are the arguments the engine's client got.
func (e *checkEngine) args(t *testing.T) []string {
	t.Helper()
	return strings.Split(strings.TrimSuffix(e.read(t, "run.argv"), "\n"), "\n")
}

// mountArg is the engine's argument for dir at its own path.
func mountArg(dir string, readOnly bool) string {
	m := "type=bind,source=" + dir + ",target=" + dir
	if readOnly {
		m += ",readonly"
	}
	return m
}

// checkAfterLaunch starts a task in a switched project and then gives its
// checks an engine that records how they run.
func checkAfterLaunch(t *testing.T, mode string) (sandboxLaunch, *checkEngine) {
	t.Helper()
	l := launchInProject(t, true, "claude", mode, func(c *config.Config) { c.Container.CPUs = "1.5" })
	if l.task.Status == model.TaskFailed {
		t.Fatalf("start failed: %s", l.task.Error)
	}
	eng := newCheckEngine(t)
	l.o.ctr.mu.Lock()
	l.o.ctr.rt.Binary = eng.bin
	l.o.ctr.mu.Unlock()
	return l, eng
}

// A check of a run with a recipe gets that recipe: its network through a
// gateway of its own, its limits, the workspace as the agent had it, the task's
// Git folder read-only and a home that no agent has.
func TestCheckGetsTheRecipe(t *testing.T) {
	for _, mode := range []string{model.PermissionReadOnly, model.PermissionAsk} {
		t.Run(mode, func(t *testing.T) {
			l, eng := checkAfterLaunch(t, mode)
			row := model.CheckRun{ID: "ckr_0123456789abcdef01234567", TaskID: l.task.ID, RunID: l.run.ID, Dir: l.repo, Command: "echo ran"}
			// What the configuration says by now is not what the run had.
			cfg := *l.o.conf()
			cfg.Container.Network, cfg.Container.CPUs = config.ContainerNetworkFull, "8"
			l.o.cfg.Store(&cfg)
			res := l.o.runCheckHere(context.Background(), row, 30*time.Second)
			if res.status != model.CheckPassed || !strings.Contains(res.output, "ran") {
				t.Fatalf("check = %+v", res)
			}
			got := eng.args(t)
			home := taskhome.CheckDir(l.dataDir, l.task.ID)
			git := filepath.Join(l.repo, ".git")
			for _, want := range [][]string{
				{"--network", "none"}, {"--cpus", "1.5"}, {"--env", "HOME=" + home},
				{"--mount", mountArg(home, false)}, {"--mount", mountArg(l.repo, mode == model.PermissionReadOnly)},
			} {
				if !hasArgs(got, want) {
					t.Errorf("no %q in %q", want, got)
				}
			}
			line := strings.Join(got, " ")
			for _, never := range []string{taskhome.AgentDir(l.dataDir, "claude"), l.o.conf().Container.Home, envPlatformToken} {
				if strings.Contains(line, never) {
					t.Errorf("the check has %s: %s", never, line)
				}
			}
			folder := ""
			for _, a := range got {
				if !strings.HasPrefix(a, "type=bind,") || !strings.Contains(a, "target="+git) {
					continue
				}
				if !strings.HasSuffix(a, ",readonly") {
					t.Errorf("writable Git mount %s", a)
				}
				folder += a
			}
			if !strings.Contains(folder, filepath.Join(l.task.ID, "git")) {
				t.Errorf("the task's Git folder is not the check's: %s", line)
			}
			key := container.CheckGatewayKey(checkContainerName(row.ID))
			if len(key) > len("run_0123456789abcdef") {
				t.Errorf("key %s is too long for a socket's path", key)
			}
			if !strings.Contains(line, key) || strings.Contains(line, sharedGatewayKey+",") {
				t.Errorf("no gateway of its own: %s", line)
			}
			l.o.ctr.mu.Lock()
			open := l.o.ctr.gateways[key]
			l.o.ctr.mu.Unlock()
			if open != nil {
				t.Error("the gateway outlived the check")
			}
		})
	}
}

// A check that cannot have its run's sandbox fails; it runs nowhere else.
func TestSandboxCheckFailsClosed(t *testing.T) {
	l, eng := checkAfterLaunch(t, model.PermissionAsk)
	ctx, marker := context.Background(), filepath.Join(l.repo, "ran")
	row := model.CheckRun{ID: "ckr_1", TaskID: l.task.ID, RunID: l.run.ID, Dir: l.repo, Command: "touch " + marker}
	fails := func(name, want string, row model.CheckRun) {
		t.Helper()
		res := l.o.runCheckHere(ctx, row, 30*time.Second)
		if res.status != model.CheckError || !strings.Contains(res.reason, want) {
			t.Errorf("%s: %+v, want %q", name, res, want)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("%s: the check ran", name)
		}
	}
	lost := row
	lost.RunID = "run_gone"
	fails("a run that is gone", "read the run it checks", lost)

	// A run from before agents had homes of their own.
	now := time.Now().UTC()
	old := *l.run.Sandbox
	old.Mounts = []model.SandboxMount{{Part: model.SandboxHome, Access: model.SandboxWrite, Shared: model.SandboxSharedTasks}}
	createEndedRun(t, l.st, model.Run{ID: "run_old", TaskID: l.task.ID, Attempt: 9, AgentKind: "claude", StartedAt: now, EndedAt: &now, Sandbox: &old})
	before := row
	before.RunID = "run_old"
	fails("an old recipe", sandboxCheckNever, before)

	if _, err := l.o.guard.Release(ctx, l.task.ID, true); err != nil {
		t.Fatal(err)
	}
	fails("no Git folder", "Start the task again", row)
	if calls := eng.read(t, "calls"); strings.Contains(calls, "run ") {
		t.Errorf("a container started:\n%s", calls)
	}
}

// Without the run's recipe a check's arguments are what they always were, one
// by one, also in a project whose other tasks have a sandbox.
func TestPlainCheckKeepsItsArguments(t *testing.T) {
	eng := newCheckEngine(t)
	o, _, repo, dataDir := checkContainerSetup(t, eng)
	row := model.CheckRun{ID: "ckr_plain", CheckID: "chk_plain", TaskID: "tsk_cc", RunID: "run_cc", Dir: repo, Command: "true"}
	if res := o.runCheckHere(context.Background(), row, 30*time.Second); res.status != model.CheckPassed {
		t.Fatalf("check = %+v", res)
	}
	got := strings.NewReplacer(repo, "REPO", dataDir, "DATA", container.Instance(dataDir), "INSTANCE", container.BuiltinImage(), "IMAGE").
		Replace(strings.TrimSpace(eng.read(t, "run.argv")))
	lines := slices.DeleteFunc(strings.Split(got, "\n"), func(s string) bool { return s == "" })
	// The user and the environment's names depend on the machine.
	if i := slices.Index(lines, "--user"); i > 0 {
		lines[i+1] = "USER"
	}
	if want := strings.Fields(plainCheckArgs); !slices.Equal(lines, want) {
		t.Errorf("arguments changed:\n%s\nwant\n%s", strings.Join(lines, " "), strings.Join(want, " "))
	}
}

// The gateway of a check that a crash left behind goes with the sweep; that of
// one that runs stays.
func TestSweepLeavesALiveCheckItsGateway(t *testing.T) {
	l, _ := checkAfterLaunch(t, model.PermissionAsk)
	ctx := context.Background()
	gw, err := l.o.openCheckGateway(ctx, checkContainerName("ckr_live"), l.run, container.Runtime{}, container.TransportSocket)
	if err != nil {
		t.Fatal(err)
	}
	stray := filepath.Join(filepath.Dir(gw.dir), container.CheckGatewayKey(checkContainerName("ckr_gone")))
	if err := os.Mkdir(stray, 0o700); err != nil {
		t.Fatal(err)
	}
	l.o.sweepContainerGateways(ctx)
	if _, err := os.Stat(stray); err == nil {
		t.Error("the stray gateway stayed")
	}
	if _, err := os.Stat(gw.dir); err != nil {
		t.Errorf("the live gateway went: %v", err)
	}
	gw.close()
	if _, err := os.Stat(gw.dir); err == nil {
		t.Error("the gateway's folder outlived the check")
	}
}

// What a person opened while the run was going, its checks reach too, and
// nothing else that was asked or refused.
func TestCheckReachesWhatWasOpened(t *testing.T) {
	l, _ := checkAfterLaunch(t, model.PermissionAsk)
	ctx := context.Background()
	for host, status := range map[string]model.SandboxQuestionStatus{
		"opened.test": model.SandboxQuestionAllowed, "refused.test": model.SandboxQuestionDenied, "asked.test": "",
	} {
		q, err := l.st.CreateSandboxQuestion(ctx, model.SandboxQuestion{TaskID: l.task.ID, RunID: l.run.ID,
			Kind: model.SandboxQuestionHost, Host: host, Port: 443})
		if err != nil {
			t.Fatal(err)
		}
		if status != "" {
			if _, err := l.st.DecideSandboxQuestion(ctx, q.ID, status, "", "", ""); err != nil {
				t.Fatal(err)
			}
		}
	}
	gw, err := l.o.openCheckGateway(ctx, "x", l.run, container.Runtime{}, container.TransportSocket)
	if err != nil {
		t.Fatal(err)
	}
	defer gw.close()
	if gw.gate.Asks != nil || gw.gate.API != nil {
		t.Error("a check's gateway asks a person or serves the API")
	}
	for host, want := range map[string]bool{"github.com": true, "opened.test": true, "refused.test": false, "asked.test": false} {
		if got := gw.gate.Policy.Allows(host, 443); got != want {
			t.Errorf("%s open = %v, want %v", host, got, want)
		}
	}
}

// A command beside the agent, as OpenCode's at a start, has the run's home,
// gateway and recipe in a container.
func TestCommandBesideTheAgentGetsTheRecipe(t *testing.T) {
	l, eng := checkAfterLaunch(t, model.PermissionReadOnly)
	h := l.o.localHost().forRun(l.run)
	if _, err := l.o.runInRunSandbox(context.Background(), h, *h.sandboxed, l.repo, "true"); err != nil {
		t.Fatal(err)
	}
	got := eng.args(t)
	for _, want := range [][]string{{"--network", "none"}, {"--mount", mountArg(l.repo, true)}, {"--mount", mountArg(h.home, false)}, {"--cpus", "1.5"}} {
		if !hasArgs(got, want) {
			t.Errorf("no %q in %q", want, got)
		}
	}
	if line := strings.Join(got, " "); !strings.Contains(line, l.run.ID+",") || strings.Contains(line, sharedGatewayKey+",") {
		t.Errorf("not the run's gateway: %s", line)
	}
}

// A runner gets the recipe with the check, and one that cannot carry it out
// never gets the check.
func TestRunnerCheckGetsTheRecipe(t *testing.T) {
	all := []string{tunnel.FeatureReview, runnerapi.FeatureContainer, runnerapi.FeatureCheckIsolation, runnerapi.FeatureSandbox,
		runnerapi.FeatureSandboxHosts, runnerapi.FeatureGitTask, runnerapi.FeatureAgentHome, runnerapi.FeatureSandboxCheck}
	for _, tc := range []struct {
		name, want string
		containers bool
		features   []string
	}{
		{"new", "", true, all},
		{"old", "update the runner", true, all[:len(all)-1]},
		{"review only", "update Delta Agent there", true, all[:1]},
		{"containers off", "needs containers", false, all},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, _, _ := newPhase3Test(t, func(c *config.Config) { c.Container.Enabled = tc.containers })
			fm := connectMachineRunner(t, o, "rnr_chk", nil, tc.features...)
			recipe, err := sandboxRecipe(model.PermissionReadOnly, sandboxValues{}, sandboxTask{AgentKind: "claude"})
			if err != nil {
				t.Fatal(err)
			}
			ctx, now, repo := context.Background(), time.Now().UTC(), t.TempDir()
			project, err := o.st.CreateProject(ctx, model.Project{Name: "remote", Path: t.TempDir(), RunnerID: fm.id, RunnerPath: repo})
			if err != nil {
				t.Fatal(err)
			}
			if err := o.st.CreateTask(ctx, model.Task{ID: "tsk_r", ProjectID: project.ID, Title: "t", Prompt: "p", RepoPath: repo,
				AgentKind: "claude", Status: model.TaskReview, RunnerID: fm.id, CreatedAt: now, UpdatedAt: now}); err != nil {
				t.Fatal(err)
			}
			if err := o.st.CreateRun(ctx, model.Run{ID: "run_r", TaskID: "tsk_r", Attempt: 1, HerdrSession: "runner:" + fm.id, AgentKind: "claude",
				Status: model.RunEnded, RunnerID: fm.id, StartedAt: now, LastActivityAt: now, Sandbox: recipe}); err != nil {
				t.Fatal(err)
			}
			var got []runnerapi.CheckRunRequest
			fm.mux.HandleFunc("POST "+runnerapi.PathContainerImage, func(w http.ResponseWriter, r *http.Request) {
				runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ContainerImageResponse{Status: container.StatusReady})
			})
			fm.mux.HandleFunc("POST "+runnerapi.PathCheckRun, func(w http.ResponseWriter, r *http.Request) {
				var in runnerapi.CheckRunRequest
				if runnerapi.Decode(w, r, &in) {
					got = append(got, in)
					code := 0
					runnerapi.WriteJSON(w, http.StatusOK, runnerapi.CheckRunResponse{Status: "passed", ExitCode: &code})
				}
			})
			row := model.CheckRun{ID: "ckr_r", TaskID: "tsk_r", RunID: "run_r", Dir: repo, Command: "true"}
			res := o.runRunnerCheck(ctx, fm.id, row, 30*time.Second)
			if tc.want != "" {
				if res.status != model.CheckError || !strings.Contains(res.reason, tc.want) || !strings.Contains(res.reason, sandboxCheckNever) || len(got) != 0 {
					t.Fatalf("check = %+v, %d sent", res, len(got))
				}
				return
			}
			if res.status != model.CheckPassed || len(got) != 1 || got[0].Container == nil {
				t.Fatalf("check = %+v, sent %+v", res, got)
			}
			c := got[0].Container
			if c.Sandbox == nil || c.Sandbox.TaskID != "tsk_r" || !sameJSON(c.Sandbox.Recipe, recipe) || c.Policy.Network != config.ContainerNetworkAllowlist {
				t.Fatalf("container = %+v", c)
			}
		})
	}
}

// taskView never shows the repository itself in place of a folder that went.
func TestTaskViewOfARun(t *testing.T) {
	own := &model.SandboxRecipe{Mounts: []model.SandboxMount{{Part: model.SandboxGit, Access: model.SandboxWrite}}}
	if got := taskView(model.Run{TaskID: "tsk_a", Sandbox: own}); got != (gitguard.TaskSpec{Key: "tsk_a", View: true}) {
		t.Errorf("own folder: %+v", got)
	}
	if got := taskView(model.Run{TaskID: "tsk_a", Sandbox: &model.SandboxRecipe{}}); got != (gitguard.TaskSpec{View: true}) {
		t.Errorf("no folder: %+v", got)
	}
}

// plainCheckArgs are the arguments from before checks knew recipes.
const plainCheckArgs = `
run
--rm
--init
--name platform-check-ckr_plain
--label dev.platform.check=chk_plain
--label dev.platform.check_run=ckr_plain
--label dev.platform.instance=INSTANCE
--label dev.platform.task=tsk_cc
--security-opt no-new-privileges
--cap-drop ALL
--user USER
--memory 6G
--memory-reservation 4G
--memory-swap 7516192768
--workdir REPO
--env HOME=DATA/container-home
--env TERM
--env COLORTERM
--env TERM_PROGRAM
--env TERM_PROGRAM_VERSION
--env LANG
--env LANGUAGE
--env LC_ALL
--env LC_CTYPE
--env LC_MESSAGES
--env NO_COLOR
--env FORCE_COLOR
--env CLAUDE_CODE_TMPDIR=/var/tmp
--mount type=bind,source=REPO,target=REPO
--mount type=bind,source=REPO/.git,target=REPO/.git
--mount type=bind,source=REPO/.git/hooks,target=REPO/.git/hooks,readonly
--mount type=bind,source=REPO/.git/config,target=REPO/.git/config,readonly
--mount type=bind,source=DATA/container-home,target=DATA/container-home
--mount type=bind,source=DATA/container/passwd,target=/etc/passwd,readonly
--mount type=bind,source=DATA/container/group,target=/etc/group,readonly IMAGE /bin/sh -c true`
