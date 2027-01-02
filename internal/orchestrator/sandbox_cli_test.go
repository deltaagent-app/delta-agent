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

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/sandbox"
	"deltaagent.app/delta-agent/internal/taskhome"
	"deltaagent.app/delta-agent/internal/transcript"
)

var agentCLIs = []string{"claude", "codex", "opencode", "agy"}

// sandboxedRun is a run of kind in mode with the recipe its project gives it.
func sandboxedRun(t *testing.T, kind, mode string) model.Run {
	t.Helper()
	r, err := sandboxRecipe(mode, sandboxValues{}, sandboxTask{AgentKind: kind, Home: sandboxHome{Own: true}})
	if err != nil {
		t.Fatal(err)
	}
	if err := sandbox.Check(r); err != nil {
		t.Fatal(err)
	}
	return model.Run{ID: "run_x", AgentKind: kind, PermissionMode: mode, Sandbox: r}
}

// In the sandbox every mode of a CLI is the same start, its checks and its own
// command sandbox off; only the switch of its provider's web search differs.
// This test pins the command lines.
func TestOneStartInTheSandbox(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	starts := map[string]string{
		"claude":   "--permission-mode bypassPermissions",
		"codex":    "-s danger-full-access -a never",
		"opencode": "--auto",
		"agy":      `--dangerously-skip-permissions --settings {"agentMode":"auto","enableTerminalSandbox":false,"toolPermission":"always-proceed"}`,
	}
	noSearch := map[string]string{"claude": " --disallowedTools=WebSearch", "codex": ` -c web_search="disabled"`}
	for _, kind := range agentCLIs {
		for _, mode := range append([]string{""}, model.PermissionModes...) {
			run := sandboxedRun(t, kind, mode)
			want := starts[kind]
			if c := run.Sandbox.Mode; c == model.PermissionReadOnly || c == model.PermissionSandbox {
				want += noSearch[kind]
			}
			got := o.runPermissionLaunch(run)
			if line := strings.Join(got.Args, " "); line != want {
				t.Errorf("%s in %q starts with\n  %s, want\n  %s", kind, mode, line, want)
			}
			if !sameJSON(got.Env, permissionLaunchFor(kind, model.PermissionFull).Env) {
				t.Errorf("%s in %q gets the environment %v", kind, mode, got.Env)
			}
			if o.runCLISandboxed(run) {
				t.Errorf("%s in %q asks for room for a sandbox of its own", kind, mode)
			}
		}
	}
}

// Without a recipe no mode but Full auto starts with the checks off: every
// run keeps the flags of its mode, whatever the sandbox's table says.
func TestChecksStayOnWithoutTheSandbox(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	off := []string{"bypassPermissions", "danger-full-access", "--auto", "--dangerously-skip-permissions"}
	for _, kind := range agentCLIs {
		for _, mode := range append([]string{""}, model.PermissionModes...) {
			run := model.Run{ID: "run_x", AgentKind: kind, PermissionMode: mode}
			got := o.runPermissionLaunch(run)
			for _, a := range got.Args {
				if slices.Contains(off, a) != (mode == model.PermissionFull) && slices.Contains(off, a) {
					t.Errorf("%s in %q starts with %s and no sandbox", kind, mode, a)
				}
			}
			if !sameJSON(got.Env, permissionLaunchFor(kind, mode).Env) {
				t.Errorf("%s in %q gets another mode's environment %v", kind, mode, got.Env)
			}
			if mode != "" && o.runCLISandboxed(run) != cliSandboxed(kind, mode) {
				t.Errorf("%s in %q lost its own sandbox", kind, mode)
			}
			if startsUnchecked(run) {
				t.Errorf("%s in %q counts as sandboxed", kind, mode)
			}
		}
	}
}

// A CLI that is not in the table keeps the flags of its mode and its own
// sandbox, also with a recipe.
func TestACLIThatDidNotPassKeepsItsMode(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	run := sandboxedRun(t, "codex", model.PermissionReadOnly)
	was := sandboxCLIs["codex"]
	delete(sandboxCLIs, "codex")
	defer func() { sandboxCLIs["codex"] = was }()
	if got, want := o.runPermissionLaunch(run).Args, permissionLaunchFor("codex", model.PermissionReadOnly).Args; !slices.Equal(got, want) {
		t.Errorf("arguments %q, want %q", got, want)
	}
	if !o.runCLISandboxed(run) {
		t.Error("its own sandbox has no room")
	}
}

// The recipe shows the provider's search as off by the agent's own setting in
// the modes where nobody answers, and as the provider's in the others.
func TestSandboxWebSearchRule(t *testing.T) {
	for _, kind := range append([]string{"aider"}, agentCLIs...) {
		for _, mode := range model.PermissionModes {
			got := sandboxedRun(t, kind, mode).Sandbox.WebSearch
			var want *model.SandboxRule
			if kind != "aider" && kind != "opencode" {
				want = &model.SandboxRule{Want: "provider", Now: "provider"}
				if mode == model.PermissionReadOnly || mode == model.PermissionSandbox {
					want = &model.SandboxRule{Want: "none", Now: "agent"}
				}
			}
			if !sameJSON(got, want) {
				t.Errorf("%s in %s: %+v, want %+v", kind, mode, got, want)
			}
		}
	}
	// A rule that claims more than a setting can hold is refused.
	r := sandboxedRun(t, "claude", model.PermissionReadOnly).Sandbox
	r.WebSearch = &model.SandboxRule{Want: "none", Now: "none"}
	if err := sandbox.Check(r); err == nil || !strings.Contains(err.Error(), "web_search") {
		t.Errorf("Check = %v", err)
	}
	// Each CLI with such a search has one way to switch it off.
	for kind, cli := range sandboxCLIs {
		if inHome := taskhome.SearchOffInHome(kind); cli.searches != (inHome || len(cli.noSearch) > 0) || inHome && len(cli.noSearch) > 0 {
			t.Errorf("%s: searches %v, flags %q, in its home %v", kind, cli.searches, cli.noSearch, inHome)
		}
	}
}

// Real starts of every CLI and mode: the container gets no looser settings for
// a sandbox of the CLI's own, the flags are the one start, and the
// conversation says what the sandbox allows.
func TestLaunchWithTheChecksOff(t *testing.T) {
	signIns := func(l *sandboxLaunch) {
		signInFile(t, l.dataDir, "codex", "auth.json")
		signInFile(t, l.dataDir, "agy", "antigravity-oauth-token")
	}
	for _, kind := range agentCLIs {
		for _, mode := range model.PermissionModes {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				l := launchInProject(t, true, kind, mode, nil, signIns)
				if l.task.Status == model.TaskFailed {
					t.Fatalf("start failed: %s", l.task.Error)
				}
				if starts := l.fake.startArgs(); len(starts) != 1 || !hasArgs(starts[0], permissionLaunchFor(kind, model.PermissionFull).Args) {
					t.Errorf("arguments %q", starts)
				} else if auto := hasArgs(starts[0], []string{agyModeFlag, agyAutoMode}); auto != (kind == "agy") {
					t.Errorf("auto mode %v in %q", auto, starts[0])
				}
				if strings.Contains(l.wrapper, "seccomp=") || strings.Contains(l.wrapper, "systempaths") {
					t.Errorf("the container is loosened for a sandbox inside it:\n%s", l.wrapper)
				}
				column, _ := sandboxMode(mode)
				hook := filepath.Join(taskhome.Dir(l.dataDir, l.task.ID), ".gemini", "config", "hooks.json")
				_, err := os.Stat(hook)
				if off := kind == "agy" && (column == model.PermissionReadOnly || column == model.PermissionSandbox); (err == nil) != off {
					t.Errorf("hook against the web search: %v, want it %v", err, off)
				}
				msgs, _, err := l.st.ListMessages(context.Background(), l.run.ID, 0, 100)
				if err != nil {
					t.Fatal(err)
				}
				want, _ := runPermissionStatus(l.run)
				if !slices.ContainsFunc(msgs, func(m model.Message) bool { return m.Content == want.text }) || !strings.Contains(want.text, "andbox") {
					t.Errorf("the conversation lacks %q", want.text)
				}
			})
		}
	}
}

// The stored mode of an agent a person added counts only where the sandbox
// holds it: everywhere else the mode is refused, and a run that has one after
// the project was switched back does not start.
func TestAddedAgentsHaveTheFourModes(t *testing.T) {
	o, _, _ := newPhase3Test(t, customAider)
	installFakeAgent(t, "aider")
	ctx := context.Background()
	open, boxed := createTestProject(t, o, "Open", t.TempDir()), createTestProject(t, o, "Boxed", t.TempDir())
	if _, err := o.SetProjectSandbox(ctx, boxed.ID, true); err != nil {
		t.Fatal(err)
	}
	create := func(project string, mode *string) (*model.TaskView, error) {
		return o.CreateTask(ctx, CreateTaskInput{Prompt: "x", ProjectID: project, AgentKind: "aider", PermissionMode: mode, Autostart: boolp(false)})
	}
	for _, mode := range model.PermissionModes {
		view, err := create(boxed.ID, strp(mode))
		if err != nil || view.PermissionMode != mode {
			t.Errorf("%s in the sandbox: %+v, %v", mode, view, err)
		}
		if _, err := create(open.ID, strp(mode)); (err == nil) != (mode == model.PermissionCLI) || err != nil && !errors.Is(err, ErrInvalid) {
			t.Errorf("%s without the sandbox: %v", mode, err)
		}
		if _, err := o.CreateTemplate(ctx, open.ID, TemplateInput{Name: strp("t " + mode), Prompt: strp("x"), AgentKind: strp("aider"), PermissionMode: strp(mode)}); (err == nil) != (mode == model.PermissionCLI) {
			t.Errorf("a template with %s without the sandbox: %v", mode, err)
		}
	}
	view, err := create(boxed.ID, strp(model.PermissionReadOnly))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.SetProjectSandbox(ctx, boxed.ID, false); err != nil {
		t.Fatal(err)
	}
	run := model.Run{ID: "run_x", AgentKind: "aider", PermissionMode: model.PermissionReadOnly}
	if r, _, err := o.runSandbox(ctx, view.Task, run); r != nil || !errors.Is(err, ErrInvalid) {
		t.Errorf("a start in Read only with the sandbox off again: %+v, %v", r, err)
	}
	run.PermissionMode = model.PermissionCLI
	if r, _, err := o.runSandbox(ctx, view.Task, run); r != nil || err != nil {
		t.Errorf("a start with its own settings: %+v, %v", r, err)
	}
}

// An agent a person added starts in the sandbox in every mode, with no flags
// of Delta Agent's.
func TestAddedAgentInTheSandbox(t *testing.T) {
	for _, mode := range model.PermissionModes {
		t.Run(mode, func(t *testing.T) {
			l := launchInProject(t, true, "aider", mode, customAider)
			column, _ := sandboxMode(mode)
			if l.task.Status == model.TaskFailed || l.run.Sandbox == nil || l.run.Sandbox.Mode != column {
				t.Fatalf("task %s %s, recipe %+v", l.task.Status, l.task.Error, l.run.Sandbox)
			}
			if got := l.o.runPermissionLaunch(l.run); len(got.Args) > 0 || len(got.Env) > 0 {
				t.Errorf("it gets %+v", got)
			}
		})
	}
}

// A runner that cannot switch the search off in the home is refused; one is
// not asked for it where a flag does it, or the mode leaves the search on.
func TestRunnerSwitchesTheWebSearchOff(t *testing.T) {
	old := func(string) bool { return false }
	for _, tc := range []struct {
		kind, mode string
		refused    bool
	}{
		{"agy", model.PermissionReadOnly, true}, {"agy", model.PermissionSandbox, true},
		{"agy", model.PermissionAsk, false}, {"claude", model.PermissionReadOnly, false}, {"codex", model.PermissionSandbox, false},
	} {
		r := sandboxedRun(t, tc.kind, tc.mode).Sandbox
		if got := !runnerHoldsSearch(old, tc.kind, r); got != tc.refused {
			t.Errorf("%s in %s refused = %v", tc.kind, tc.mode, got)
		}
	}
	o, _, _ := newPhase3Test(t, func(c *config.Config) { c.Container.Enabled = true })
	run := sandboxedRun(t, transcript.AgentAgy, model.PermissionReadOnly)
	fm := connectMachineRunner(t, o, "rnr_box", nil, runnerapi.FeatureContainer, runnerapi.FeatureSandbox, runnerapi.FeatureGitTask,
		runnerapi.FeatureSandboxHosts, runnerapi.FeatureAgentHome, runnerapi.FeatureTaskHome)
	run.RunnerID = fm.id
	task := model.Task{ID: "tsk_box", RunnerID: fm.id, RepoPath: "/runner/repo", AgentKind: run.AgentKind}
	if _, err := o.prepareRunScope(context.Background(), fm.host.forRun(run), task, run); !errors.Is(err, errSandboxSearchOldRunner) {
		t.Errorf("prepareRunScope = %v", err)
	}
}
