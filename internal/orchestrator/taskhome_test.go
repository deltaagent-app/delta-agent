//go:build unix

package orchestrator

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/taskhome"
	"deltaagent.app/delta-agent/internal/transcript"
)

// signInFile writes a stand-in sign-in for agent in its folder in dataDir.
func signInFile(t *testing.T, dataDir, agent, name string) string {
	t.Helper()
	dir := taskhome.SignInDir(dataDir, agent)
	writeTestFile(t, filepath.Join(dir, name), "stand-in")
	return dir
}

// claudeSignIn writes a stand-in for Claude Code's own sign-in in the home its
// sandboxed tasks share in dataDir, and returns that home.
func claudeSignIn(t *testing.T, dataDir string) string {
	t.Helper()
	home := taskhome.AgentDir(dataDir, "claude")
	writeTestFile(t, filepath.Join(home, ".claude", ".credentials.json"), "{}")
	return home
}

// noClaudeSignIn takes the one away that launchInProject wrote.
func noClaudeSignIn(t *testing.T) func(*sandboxLaunch) {
	return func(l *sandboxLaunch) {
		t.Helper()
		if err := os.RemoveAll(taskhome.AgentDir(l.dataDir, "claude")); err != nil {
			t.Fatal(err)
		}
	}
}

// customAider adds an agent of the person's own.
func customAider(c *config.Config) {
	c.Agents.Custom = append(c.Agents.Custom, config.CustomAgent{Kind: "aider", Label: "Aider", Binary: "aider", Transcripts: "terminal"})
}

// holdClaude has Delta Agent hold a stand-in sign-in for Claude's default
// account.
func holdClaude(t *testing.T) func(*sandboxLaunch) {
	return func(l *sandboxLaunch) {
		t.Helper()
		if _, err := l.o.SetAgentLogin(context.Background(), AgentLoginInput{
			Kind: "claude", Method: model.LoginAPIKey, Value: heldClaudeKey,
		}); err != nil {
			t.Fatal(err)
		}
	}
}

// A task whose agent can sign in there gets a home of its own and at most its
// own agent's sign-in; any other has the home of its agent. None has the home
// every container shares or another agent's, and the recipe says which it is.
func TestSandboxHomePerAgent(t *testing.T) {
	for _, tc := range []struct {
		name, kind, model string
		held              bool
		own               bool
		signIn            string
	}{
		{name: "codex", kind: "codex", own: true, signIn: model.SandboxWrite},
		{name: "agy", kind: "agy", own: true, signIn: model.SandboxRead},
		{name: "claude with a held sign-in", kind: "claude", held: true, own: true},
		{name: "claude with its own", kind: "claude"},
		{name: "opencode", kind: "opencode"},
		{name: "an agent a person added", kind: "aider"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var before []func(*sandboxLaunch)
			if tc.held {
				before = append(before, holdClaude(t))
			}
			before = append(before, func(l *sandboxLaunch) {
				signInFile(t, l.dataDir, "codex", "auth.json")
				signInFile(t, l.dataDir, "agy", "antigravity-oauth-token")
			})
			l := launchInProject(t, true, tc.kind, model.PermissionAsk, customAider, before...)
			if l.task.Status == model.TaskFailed {
				t.Fatalf("start failed: %s", l.task.Error)
			}
			if l.run.Sandbox.OwnHome() != tc.own || !l.run.Sandbox.ApartHome() || l.run.Sandbox.Access(model.SandboxSignInFolder) != tc.signIn {
				t.Fatalf("recipe mounts = %+v", l.run.Sandbox.Mounts)
			}
			homes := map[string]string{"shared": filepath.Join(l.dataDir, "container-home"), "own": taskhome.Dir(l.dataDir, l.task.ID)}
			for _, agent := range []string{"claude", "codex", "opencode", "agy", "aider"} {
				homes[agent] = taskhome.AgentDir(l.dataDir, agent)
			}
			home := homes[tc.kind]
			if tc.own {
				home = homes["own"]
			}
			for name, dir := range homes {
				if got := strings.Contains(l.wrapper, "source="+dir+","); got != (dir == home) {
					t.Errorf("home %s mounted = %v:\n%s", name, got, l.wrapper)
				}
			}
			if !strings.Contains(l.wrapper, "'HOME="+home+"'") {
				t.Errorf("HOME is not %s:\n%s", home, l.wrapper)
			}
			for _, agent := range []string{"codex", "agy"} {
				dir := taskhome.SignInDir(l.dataDir, agent)
				want := agent == tc.kind
				if got := strings.Contains(l.wrapper, bindMount(dir, tc.signIn == model.SandboxRead)); got != want {
					t.Errorf("sign-in of %s mounted = %v, want %v", agent, got, want)
				}
			}
			if got := l.o.runHome(l.run); got != home {
				t.Errorf("the server reads %s, want %s", got, home)
			}
		})
	}
}

// Without a sign-in for the sandbox the start fails with what to do about it;
// it never falls back to the home every container shares, signed in or not.
func TestSandboxWithoutASignInFailsTheStart(t *testing.T) {
	for _, kind := range []string{"codex", "claude"} {
		t.Run(kind, func(t *testing.T) {
			l := launchInProject(t, true, kind, model.PermissionAsk, nil, noClaudeSignIn(t), func(l *sandboxLaunch) {
				home := l.o.conf().Container.Home
				writeTestFile(t, filepath.Join(home, ".claude", ".credentials.json"), "{}")
				writeTestFile(t, filepath.Join(home, ".codex", "auth.json"), "{}")
			})
			if l.task.Status != model.TaskFailed || !strings.Contains(l.task.Error, "container login "+kind+" --sandbox") {
				t.Fatalf("task = %s %q", l.task.Status, l.task.Error)
			}
			if n := len(l.fake.startArgs()); n != 0 {
				t.Fatalf("%d agents started", n)
			}
		})
	}
}

// A retry finds its home as the last run left it and resumes; when the task
// has another home by then it starts fresh, and says so.
func TestRetryKeepsTheTasksHome(t *testing.T) {
	l := launchInProject(t, true, "claude", model.PermissionAsk, nil, holdClaude(t))
	if l.task.Status == model.TaskFailed {
		t.Fatalf("start failed: %s", l.task.Error)
	}
	ctx := context.Background()
	home := taskhome.Dir(l.dataDir, l.task.ID)
	left := filepath.Join(home, ".claude", "left-by-the-first-run")
	writeTestFile(t, left, "x")
	retry := func() (model.Run, map[string]any) {
		t.Helper()
		if _, err := l.o.StopTask(ctx, l.task.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := l.o.RetryTask(ctx, l.task.ID); err != nil {
			t.Fatal(err)
		}
		run, err := l.st.LatestRun(ctx, l.task.ID)
		if err != nil {
			t.Fatal(err)
		}
		events, err := l.st.ListEvents(ctx, l.task.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		var payload map[string]any
		for _, e := range events {
			if e.Type == "run.starting" && e.RunID == run.ID {
				payload = e.Payload
			}
		}
		return *run, payload
	}
	run, _ := retry()
	if !run.Resumed || !run.Sandbox.OwnHome() || l.o.runHome(run) != home {
		t.Fatalf("retry: resumed %v, home %s", run.Resumed, l.o.runHome(run))
	}
	requireKept(t, left)

	// The sign-in Delta Agent held is gone: the task needs its agent's home.
	if err := l.o.DeleteAgentLogin(ctx, "claude", DefaultClaudeAccountID); err != nil {
		t.Fatal(err)
	}
	run, event := retry()
	if run.Resumed || run.Sandbox.OwnHome() || event["resume_skipped"] != "other_home" {
		t.Fatalf("after the change: resumed %v, own home %v, event %v", run.Resumed, run.Sandbox.OwnHome(), event)
	}
	requireKept(t, left)

	// The next one finds the agent's home again.
	if run, _ = retry(); !run.Resumed || l.o.runHome(run) != taskhome.AgentDir(l.dataDir, "claude") {
		t.Fatalf("in the agent's home: resumed %v, home %s", run.Resumed, l.o.runHome(run))
	}
}

// writeTaskHome makes the home a run of the task named name leaves, with a
// link out of it, and returns its folder.
func writeTaskHome(t *testing.T, data, name, outside string) string {
	t.Helper()
	dir := filepath.Join(taskhome.Root(data), name)
	writeTestFile(t, filepath.Join(dir, "home", ".codex", "sessions", "s.jsonl"), "said")
	if err := os.Symlink(outside, filepath.Join(dir, "home", "out")); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Deleting a task, retention and the sweep after a restart each remove that
// task's home only, follow no link in it and leave the sign-ins.
func TestTaskHomesGoWithTheirTask(t *testing.T) {
	o, data := newScopeCleanupTest(t)
	ctx := context.Background()
	outside := t.TempDir()
	writeTestFile(t, filepath.Join(outside, "kept"), "x")
	signIn := signInFile(t, data, "codex", "auth.json")
	createTestTask(t, o.st, "tsk_home_gone", model.TaskDone)
	createTestTask(t, o.st, "tsk_home_kept", model.TaskDone)
	old := time.Now().UTC().AddDate(0, 0, -30)
	if err := o.st.CreateTask(ctx, model.Task{ID: "tsk_home_old", Title: "old", Prompt: "old", RepoPath: t.TempDir(), AgentKind: "claude",
		Status: model.TaskDone, CreatedAt: old, UpdatedAt: old, FinishedAt: &old}); err != nil {
		t.Fatal(err)
	}
	homes := map[string]string{}
	for _, id := range []string{"tsk_home_gone", "tsk_home_kept", "tsk_home_old", "tsk_home_unknown"} {
		homes[id] = writeTaskHome(t, data, id, outside)
	}
	if _, err := o.DeleteTask(ctx, "tsk_home_gone"); err != nil {
		t.Fatal(err)
	}
	requireGone(t, homes["tsk_home_gone"])
	requireKept(t, homes["tsk_home_old"])
	setConfig(o, func(c *config.Config) { c.Storage.RetentionDays = 7 })
	o.runRetention(ctx)
	requireGone(t, homes["tsk_home_old"])
	requireKept(t, homes["tsk_home_unknown"])
	o.sweepTaskScopeDirs(ctx)
	requireGone(t, homes["tsk_home_unknown"])
	requireKept(t, filepath.Join(homes["tsk_home_kept"], "home", ".codex", "sessions", "s.jsonl"))
	requireKept(t, filepath.Join(outside, "kept"))
	requireKept(t, filepath.Join(signIn, "auth.json"))
}

// The server reads a run's transcript in the run's own home, and not through
// a link the agent planted there.
func TestTranscriptOfATaskHome(t *testing.T) {
	o, data := newScopeCleanupTest(t)
	setConfig(o, func(c *config.Config) {
		c.Container.Enabled, c.Container.Home = true, filepath.Join(data, "container-home")
	})
	taskhome.Confine(data)
	o.tr = transcript.NewRegistry(transcript.Deps{HomeDir: t.TempDir()})
	recipe, err := sandboxRecipe(model.PermissionAsk, sandboxValues{}, sandboxTask{AgentKind: "claude", Home: sandboxHome{Own: true}})
	if err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	task := model.Task{ID: "tsk_log", RepoPath: repo, AgentKind: "claude"}
	run := model.Run{ID: "run_log", TaskID: task.ID, AgentKind: "claude", AgentSessionID: "sess-log", Sandbox: recipe}
	log := filepath.Join(taskhome.Dir(data, task.ID), ".claude", "projects", "-work", "sess-log.jsonl")
	writeClaudeLog(t, log, claudeCallLine(time.Now(), "m1", 1, 2, 0, 0))
	if _, _, path, err := o.openLocalRecovery(task, run, time.Time{}); err != nil || path != log {
		t.Fatalf("transcript = %s, %v; want %s", path, err, log)
	}
	outside := filepath.Join(t.TempDir(), "sess-log.jsonl")
	if err := os.Rename(log, outside); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, log); err != nil {
		t.Fatal(err)
	}
	if _, _, path, err := o.openLocalRecovery(task, run, time.Time{}); err == nil {
		t.Fatalf("a linked transcript was read: %s", path)
	}
}

// An agent's folder for another task's run in its own home says nothing about
// that run, and the sweep removes the folders of its own ended runs.
func TestToolCallSweepOfATaskHome(t *testing.T) {
	o, data := newScopeCleanupTest(t)
	taskhome.Confine(data)
	ctx := context.Background()
	recipe, err := sandboxRecipe(model.PermissionAsk, sandboxValues{}, sandboxTask{AgentKind: "claude", Home: sandboxHome{Own: true}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, id := range []string{"tsk_sweep_a", "tsk_sweep_b"} {
		createTestTask(t, o.st, id, model.TaskRunning)
		createEndedRun(t, o.st, model.Run{ID: "run_ended_" + id, TaskID: id, Attempt: 1, AgentKind: "claude", StartedAt: now, EndedAt: &now, Sandbox: recipe})
	}
	live := model.Run{ID: "run_live_a", TaskID: "tsk_sweep_a", AgentKind: "claude", Sandbox: recipe}
	h := o.localHost().forRun(model.Run{TaskID: live.TaskID, Sandbox: recipe})
	if err := os.MkdirAll(h.home, 0o700); err != nil {
		t.Fatal(err)
	}
	dirs := map[string]string{}
	for _, id := range []string{"run_live_a", "run_ended_tsk_sweep_a", "run_ended_tsk_sweep_b"} {
		dir, err := o.toolCallsDirOn(h, id)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(dir, "settings.json"), "{}")
		dirs[id] = dir
	}
	o.sweepToolCallsOn(ctx, o.localHost(), map[string]model.Run{live.ID: live})
	requireKept(t, dirs["run_live_a"])
	requireGone(t, dirs["run_ended_tsk_sweep_a"])
	requireKept(t, dirs["run_ended_tsk_sweep_b"])
	// The run ended: one more sweep reads its home.
	end := time.Now().UTC()
	createEndedRun(t, o.st, model.Run{ID: live.ID, TaskID: live.TaskID, Attempt: 2, AgentKind: "claude", StartedAt: now, EndedAt: &end, Sandbox: recipe})
	o.sweepToolCallsOn(ctx, o.localHost(), nil)
	requireGone(t, dirs["run_live_a"])
}

// Claude's tasks with its own sign-in share a home, with the folders of each
// run in it: the sweep removes those of ended runs and no other run's.
func TestToolCallSweepOfAnAgentHome(t *testing.T) {
	o, data := newScopeCleanupTest(t)
	taskhome.Confine(data)
	recipe := func(h sandboxHome) *model.SandboxRecipe { return &model.SandboxRecipe{Mounts: h.mounts()} }
	now := time.Now().UTC()
	h := o.localHost().forRun(model.Run{AgentKind: "claude", Sandbox: recipe(sandboxHome{})})
	if want := taskhome.AgentDir(data, "claude"); h.home != want {
		t.Fatalf("home = %s, want %s", h.home, want)
	}
	live := map[string]model.Run{}
	dirs := map[string]string{}
	for id, r := range map[string]*model.SandboxRecipe{"live": recipe(sandboxHome{}), "ended": recipe(sandboxHome{}), "other": recipe(sandboxHome{Own: true})} {
		createTestTask(t, o.st, "tsk_"+id, model.TaskRunning)
		run := model.Run{ID: "run_" + id, TaskID: "tsk_" + id, Attempt: 1, AgentKind: "claude", StartedAt: now, Sandbox: r}
		if id == "live" {
			live[run.ID] = run
		} else {
			run.EndedAt = &now
			createEndedRun(t, o.st, run)
		}
		dir, err := o.toolCallsDirOn(h, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		writeTestFile(t, filepath.Join(dir, "settings.json"), "{}")
		dirs[id] = dir
	}
	o.sweepToolCallsOn(context.Background(), o.localHost(), live)
	requireKept(t, dirs["live"])
	requireGone(t, dirs["ended"])
	requireKept(t, dirs["other"])
}

// A runner gives Claude's tasks the home they share there, and one of an
// older build, which would mount the home every container shares, is refused.
func TestRunnerAgentHome(t *testing.T) {
	o, _, _ := newPhase3Test(t, func(c *config.Config) { c.Container.Enabled = true })
	recipe, err := sandboxRecipe(model.PermissionAsk, sandboxValues{}, sandboxTask{AgentKind: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id  string
		new []string
	}{{"rnr_agent_home", []string{runnerapi.FeatureAgentHome}}, {"rnr_agent_home_old", nil}} {
		fm := connectMachineRunner(t, o, tc.id, nil, append(tc.new, runnerapi.FeatureContainer, runnerapi.FeatureSandbox,
			runnerapi.FeatureGitTask, runnerapi.FeatureSandboxHosts, runnerapi.FeatureTaskHome)...)
		want := taskhome.AgentDir(fm.m.DataDir, "claude")
		asked := false
		fm.mux.HandleFunc("POST "+runnerapi.PathContainerPrepare, func(w http.ResponseWriter, _ *http.Request) {
			asked = true
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ContainerPrepareResponse{
				Engine: runnerapi.ContainerEngine{Name: "podman", Binary: "/usr/bin/podman"},
				Plan:   runnerapi.ContainerPlan{Image: "platform-agent:1", Kind: "builtin"},
				Opts:   []string{"run", "--rm", "--network", "none"}, Gateway: true, Home: want,
			})
		})
		task := model.Task{ID: "tsk_box", RunnerID: fm.id, RepoPath: "/runner/repo", AgentKind: "claude"}
		run := model.Run{ID: "run_box", TaskID: task.ID, RunnerID: fm.id, AgentKind: "claude", Sandbox: recipe}
		h := fm.host.forRun(run)
		if got := h.readHome(); got != want {
			t.Errorf("the server reads %s on the runner, want %s", got, want)
		}
		_, err := o.prepareRunScope(context.Background(), h, task, run)
		if tc.new != nil && err != nil {
			t.Error(err)
		}
		if tc.new == nil && (asked || err == nil || !strings.Contains(err.Error(), "update the runner")) {
			t.Errorf("a runner without agent homes: asked %v, %v", asked, err)
		}
	}
}

// A runner makes the task's home in its own data directory and the server
// reads there; an older runner, or one that answers with another home, is
// refused.
func TestRunnerTaskHome(t *testing.T) {
	o, _, _ := newPhase3Test(t, func(c *config.Config) { c.Container.Enabled = true })
	recipe, err := sandboxRecipe(model.PermissionAsk, sandboxValues{}, sandboxTask{AgentKind: "codex",
		Home: sandboxHome{Own: true, SignIn: model.SandboxWrite}})
	if err != nil {
		t.Fatal(err)
	}
	fm := connectMachineRunner(t, o, "rnr_home", nil, runnerapi.FeatureContainer, runnerapi.FeatureSandbox,
		runnerapi.FeatureGitTask, runnerapi.FeatureSandboxHosts, runnerapi.FeatureTaskHome)
	want := taskhome.Dir(fm.m.DataDir, "tsk_box")
	answer := want
	fm.mux.HandleFunc("POST "+runnerapi.PathContainerPrepare, func(w http.ResponseWriter, _ *http.Request) {
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ContainerPrepareResponse{
			Engine: runnerapi.ContainerEngine{Name: "podman", Binary: "/usr/bin/podman"},
			Plan:   runnerapi.ContainerPlan{Image: "platform-agent:1", Kind: "builtin"},
			Opts:   []string{"run", "--rm", "--network", "none"}, Gateway: true, Home: answer,
		})
	})
	ctx := context.Background()
	task := model.Task{ID: "tsk_box", RunnerID: fm.id, RepoPath: "/runner/repo", AgentKind: transcript.AgentCodex}
	run := model.Run{ID: "run_box", TaskID: task.ID, RunnerID: fm.id, AgentKind: transcript.AgentCodex, Sandbox: recipe}
	h := fm.host.forRun(model.Run{TaskID: task.ID, Sandbox: recipe})
	if got := h.readHome(); got != want {
		t.Errorf("the server reads %s on the runner, want %s", got, want)
	}
	if _, err := o.prepareRunScope(ctx, h, task, run); err != nil {
		t.Fatal(err)
	}
	answer = filepath.Join(fm.m.DataDir, "container-home")
	if _, err := o.prepareRunScope(ctx, h, task, run); err == nil {
		t.Error("a runner that used another home was accepted")
	}
	old := connectMachineRunner(t, o, "rnr_home_old", nil, runnerapi.FeatureContainer, runnerapi.FeatureSandbox,
		runnerapi.FeatureGitTask, runnerapi.FeatureSandboxHosts)
	task.RunnerID, run.RunnerID = old.id, old.id
	if _, err := o.prepareRunScope(ctx, old.host.forRun(model.Run{TaskID: task.ID, Sandbox: recipe}), task, run); err == nil || !strings.Contains(err.Error(), "update the runner") {
		t.Errorf("a runner without task homes: %v", err)
	}
}

// Deleting a task removes its home on the runner too.
func TestDeleteRemovesTheHomeOnTheRunner(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	fm := connectMachineRunner(t, o, "rnr_home_del", nil)
	now := time.Now()
	dirs := map[string]string{}
	for _, id := range []string{"tsk_rhome_gone", "tsk_rhome_kept"} {
		createRunnerTask(t, st, id, fm.id, "/srv/repo", model.TaskDone, now)
		createEndedRunnerRun(t, o, "run_"+id, id, fm.id)
		dirs[id] = writeTaskHome(t, fm.m.DataDir, id, t.TempDir())
	}
	if _, err := o.DeleteTask(context.Background(), "tsk_rhome_gone"); err != nil {
		t.Fatal(err)
	}
	requireGone(t, dirs["tsk_rhome_gone"])
	requireKept(t, dirs["tsk_rhome_kept"])
}

// Claude's warning about skipping permission checks is answered in a home of
// the sandbox, the task's own or Claude's, once an admin accepted it, with who
// and when.
func TestClaudeWarningAcceptedForTheServer(t *testing.T) {
	accept := func(l *sandboxLaunch) {
		ctx := model.WithActor(context.Background(), model.Actor{ID: "usr_ada", Name: "Ada"})
		n, err := l.o.SetAgentNotice(ctx, model.NoticeClaudeSkipPermissions, true)
		if err != nil || n.AcceptedBy != "Ada" || n.AcceptedByID != "usr_ada" || n.AcceptedAt == nil {
			t.Fatalf("SetAgentNotice = %+v, %v", n, err)
		}
		// Accepting it again keeps the first answer.
		if again, err := l.o.SetAgentNotice(context.Background(), model.NoticeClaudeSkipPermissions, true); err != nil || again.AcceptedBy != "Ada" {
			t.Fatalf("again = %+v, %v", again, err)
		}
	}
	for _, tc := range []struct {
		name   string
		before []func(*sandboxLaunch)
		want   bool
	}{
		{"accepted", []func(*sandboxLaunch){holdClaude(t), accept}, true},
		{"not accepted", []func(*sandboxLaunch){holdClaude(t)}, false},
		{"accepted in the home of Claude", []func(*sandboxLaunch){accept}, true},
		{"not accepted in the home of Claude", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := launchInProject(t, true, "claude", model.PermissionFull, nil, tc.before...)
			if l.task.Status == model.TaskFailed {
				t.Fatalf("start failed: %s", l.task.Error)
			}
			args := strings.Join(l.fake.startArgs()[0], " ")
			if got := strings.Contains(args, claudeSkipWarning); got != tc.want {
				t.Errorf("arguments name %s = %v, want %v: %s", claudeSkipWarning, got, tc.want, args)
			}
		})
	}
	o, _ := newTestOrchestrator(t)
	if _, err := o.SetAgentNotice(context.Background(), "unknown", true); err == nil {
		t.Error("an unknown notice was accepted")
	}
	if n, err := o.SetAgentNotice(context.Background(), model.NoticeClaudeSkipPermissions, false); err != nil || n.AcceptedAt != nil {
		t.Errorf("withdrawn = %+v, %v", n, err)
	}
}

// The person's own instructions come only in a project an admin switched on.
func TestSandboxPersonalSwitch(t *testing.T) {
	on := func(l *sandboxLaunch) {
		home, _ := os.UserHomeDir()
		writeTestFile(t, filepath.Join(home, ".claude", "CLAUDE.md"), "be brief")
		if p, err := l.o.SetProjectSandboxPersonal(context.Background(), l.task.ProjectID, true); err != nil || !p.SandboxPersonal {
			t.Fatalf("SetProjectSandboxPersonal = %+v, %v", p, err)
		}
	}
	l := launchInProject(t, true, "claude", model.PermissionAsk, nil, holdClaude(t), on)
	if l.task.Status == model.TaskFailed {
		t.Fatalf("start failed: %s", l.task.Error)
	}
	home := taskhome.Dir(l.dataDir, l.task.ID)
	if got, err := os.ReadFile(filepath.Join(home, ".claude", "CLAUDE.md")); err != nil || string(got) != "be brief" {
		t.Errorf("instructions = %q, %v", got, err)
	}
	if !strings.Contains(l.wrapper, bindMount(taskhome.PersonalDir(home), true)) {
		t.Errorf("no read-only copy mounted:\n%s", l.wrapper)
	}
	if l.run.Sandbox.Access(model.SandboxPersonal) != model.SandboxRead {
		t.Errorf("recipe = %+v", l.run.Sandbox.Mounts)
	}
}

// An added Claude account without a key runs in the sandbox on its own folder
// in the home that Claude's tasks share, and never on another account's
// sign-in there.
func TestAddedClaudeAccountInTheSandbox(t *testing.T) {
	for name, signedIn := range map[string]bool{"signed in": true, "only the default account is": false} {
		t.Run(name, func(t *testing.T) {
			var work model.ClaudeAccount
			var dir string
			l := launchPrepared(t, true, SandboxProjectInput{}, "claude", model.PermissionAsk, nil, func(l *sandboxLaunch, task *model.Task) {
				work = addTestClaudeAccount(t, l.o, "Work")
				task.AgentAccount, task.AgentConfigDir = work.ID, work.ConfigDir
				if signedIn {
					var err error
					if dir, err = taskhome.MakeClaudeAccount(taskhome.AgentDir(l.dataDir, "claude"), work.ID); err != nil {
						t.Fatal(err)
					}
					writeTestFile(t, filepath.Join(dir, ".credentials.json"), "{}")
				}
			})
			if !signedIn {
				if want := "container login claude --sandbox --account " + work.ID; l.task.Status != model.TaskFailed || !strings.Contains(l.task.Error, want) {
					t.Fatalf("task = %s %q, want it to name %s", l.task.Status, l.task.Error, want)
				}
				return
			}
			if l.task.Status == model.TaskFailed {
				t.Fatalf("start failed: %s", l.task.Error)
			}
			env := l.fake.workspaceEnvs()[0]
			if env[claudeConfigDirEnvName] != dir {
				t.Errorf("CLAUDE_CONFIG_DIR = %q, want %q", env[claudeConfigDirEnvName], dir)
			}
			if raw, err := os.ReadFile(filepath.Join(dir, claudeGlobalConfigName)); err != nil || !strings.Contains(string(raw), "hasCompletedOnboarding") {
				t.Errorf("the first-run screens in its folder = %s, %v", raw, err)
			}
			h := l.o.localHost().forRun(l.run)
			if got := l.o.claudeSettingsDirOn(context.Background(), h, work.ID, work.ConfigDir); got != dir {
				t.Errorf("its settings are read in %s, want %s", got, dir)
			}
			if got := l.o.claudeRunReadDir(l.run, work.ConfigDir); got != filepath.Join(l.o.runHome(l.run), ".claude") {
				t.Errorf("its conversations are read in %s", got)
			}
		})
	}
}
