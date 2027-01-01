//go:build unix

package orchestrator

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// sandboxLaunch is one task started in a project, with the switch on or off.
type sandboxLaunch struct {
	o       *Orchestrator
	st      *store.Store
	fake    *resumeFakeHerdr
	repo    string
	dataDir string
	task    model.Task
	run     model.Run
	wrapper string
	event   map[string]any
}

func launchInProject(t *testing.T, on bool, kind, mode string, mutate func(*config.Config)) sandboxLaunch {
	t.Helper()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	eng := newFakeEngine(t)
	stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: eng.bin}, nil)
	l := sandboxLaunch{dataDir: t.TempDir(), repo: newGitRepo(t)}
	base := containerConfig(t, l.dataDir)
	l.o, l.st, l.fake = newPhase3Test(t, func(c *config.Config) {
		base(c)
		c.Container.Allow = []string{"github.com"}
		if mutate != nil {
			mutate(c)
		}
	})
	installFakeAgent(t, kind)
	l.fake.mu.Lock()
	l.fake.shell = "bash"
	l.fake.mu.Unlock()
	l.o.SetContainerAPI(func(taskID string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("api " + taskID)) })
	})
	ctx := context.Background()
	project, err := l.st.CreateProject(ctx, model.Project{Name: "Atlas", Path: l.repo})
	if err != nil {
		t.Fatal(err)
	}
	if on {
		if p, err := l.o.SetProjectSandbox(ctx, project.ID, true); err != nil || !p.Sandbox {
			t.Fatalf("SetProjectSandbox = %+v, %v", p, err)
		}
	}
	const id = "tsk_box"
	if err := l.st.CreateTask(ctx, model.Task{ID: id, ProjectID: project.ID, Title: "b", Prompt: "do", RepoPath: l.repo,
		AgentKind: kind, Status: model.TaskQueued, PermissionMode: mode}); err != nil {
		t.Fatal(err)
	}
	// A start that is refused answers with an error and a failed task.
	_, _ = l.o.StartTask(ctx, id)
	task, err := l.st.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	l.task = *task
	runs, err := l.st.ListRuns(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) > 0 {
		l.run = runs[0]
	}
	body, _ := os.ReadFile(filepath.Join(l.dataDir, "task-scope", id, "bin", kind))
	l.wrapper = string(body)
	events, err := l.st.ListEvents(ctx, id, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Type == "run.starting" {
			l.event = e.Payload
		}
	}
	return l
}

func bindMount(dir string, readOnly bool) string {
	m := "type=bind,source=" + dir + ",target=" + dir
	if readOnly {
		m += ",readonly"
	}
	return "'--mount' " + shellQuote(m) + " "
}

// Without the switch nothing of the recipe reaches a start, for every agent
// and mode: no recipe with the run or on the timeline, the server's network,
// a writable workspace and the arguments of the permission mode.
func TestLaunchWithoutTheSandboxSwitch(t *testing.T) {
	for _, kind := range []string{"claude", "codex", "opencode", "agy"} {
		for _, mode := range model.PermissionModes {
			t.Run(kind+"/"+mode, func(t *testing.T) {
				l := launchInProject(t, false, kind, mode, nil)
				if l.task.Status == model.TaskFailed || l.run.Sandbox != nil {
					t.Fatalf("task %s, recipe %+v", l.task.Status, l.run.Sandbox)
				}
				if _, ok := l.event["sandbox"]; ok || l.event == nil {
					t.Errorf("run.starting = %v", l.event)
				}
				if !strings.Contains(l.wrapper, bindMount(l.repo, false)) || strings.Contains(l.wrapper, "'--network'") ||
					strings.Contains(l.wrapper, "HTTPS_PROXY") || strings.Contains(l.wrapper, artifacts.WorkDir) {
					t.Errorf("wrapper:\n%s", l.wrapper)
				}
				if starts := l.fake.startArgs(); len(starts) != 1 || !hasArgs(starts[0], permissionLaunchFor(kind, mode).Args) {
					t.Errorf("arguments %q lack the mode's %q", starts, permissionLaunchFor(kind, mode).Args)
				}
			})
		}
	}
}

// hasArgs reports whether the flags of want are all among got. agy's settings
// go to a file, so only flags are compared.
func hasArgs(got, want []string) bool {
	for _, a := range want {
		if strings.HasPrefix(a, "-") && a != "--settings" && !slices.Contains(got, a) {
			return false
		}
	}
	return true
}

// With the switch on, the container starts from the recipe of its mode: no
// network but the gateway, which holds the mode's hosts; a read-only workspace
// with a writable artifact folder in Read only; and the agent's own flags as
// they were.
func TestLaunchFromTheSandboxRecipe(t *testing.T) {
	connect := func(host string) string {
		return "CONNECT " + host + ":443 HTTP/1.1\r\nHost: " + host + ":443\r\n\r\n"
	}
	const refused = "HTTP/1.1 403"
	for _, mode := range model.PermissionModes {
		t.Run(mode, func(t *testing.T) {
			l := launchInProject(t, true, "claude", mode, nil)
			if l.task.Status == model.TaskFailed {
				t.Fatalf("start failed: %s", l.task.Error)
			}
			column, err := sandboxMode(mode)
			if err != nil {
				t.Fatal(err)
			}
			if l.run.Sandbox == nil || l.run.Sandbox.Mode != column {
				t.Fatalf("stored recipe = %+v, want mode %s", l.run.Sandbox, column)
			}
			if l.event["sandbox"] == nil {
				t.Errorf("run.starting does not name the recipe: %v", l.event)
			}
			for _, want := range []string{"'--network' 'none'", "'HTTPS_PROXY=" + container.GatewayURL() + "'"} {
				if !strings.Contains(l.wrapper, want) {
					t.Errorf("wrapper lacks %s", want)
				}
			}
			reads := column == model.PermissionReadOnly
			work := filepath.Join(l.repo, artifacts.WorkDir)
			tree, folder := strings.Index(l.wrapper, bindMount(l.repo, reads)), strings.Index(l.wrapper, bindMount(work, false))
			if tree < 0 || (folder > tree) != reads {
				t.Errorf("workspace mount at %d, artifact folder at %d:\n%s", tree, folder, l.wrapper)
			}
			if starts := l.fake.startArgs(); len(starts) != 1 || !hasArgs(starts[0], permissionLaunchFor("claude", mode).Args) {
				t.Errorf("arguments %q", starts)
			}
			if got, err := l.o.SandboxReadsOnly(context.Background(), l.task.ID); err != nil || got != reads {
				t.Errorf("token reads only = %v, %v; want %v", got, err, reads)
			}

			// A name that does not resolve is refused otherwise than one the
			// recipe does not allow.
			dir := filepath.Join(l.dataDir, "container", "gw", l.run.ID)
			if resp := gatewayRequest(t, dir, connect("not-listed.invalid")); strings.HasPrefix(resp, refused) == (column == model.PermissionFull) {
				t.Errorf("a host outside the list: %q", resp)
			}
			if reads {
				if resp := gatewayRequest(t, dir, connect("github.com")); !strings.HasPrefix(resp, refused) {
					t.Errorf("Read only reaches a listed host: %q", resp)
				}
			}

			// A server that restarts reopens the gateway from the stored
			// recipe, also after the project's switch went off.
			ctx := context.Background()
			if _, err := l.o.SetProjectSandbox(ctx, l.task.ProjectID, false); err != nil {
				t.Fatal(err)
			}
			l.o.ctr.mu.Lock()
			gw := l.o.ctr.gateways[l.run.ID]
			delete(l.o.ctr.gateways, l.run.ID)
			l.o.ctr.mu.Unlock()
			if gw == nil {
				t.Fatal("the run has no gateway")
			}
			_ = gw.srv.Close()
			l.o.sweepContainerGateways(ctx)
			if resp := gatewayRequest(t, dir, connect("not-listed.invalid")); strings.HasPrefix(resp, refused) == (column == model.PermissionFull) {
				t.Errorf("a host outside the list after a restart: %q", resp)
			}
		})
	}
}

// The switch on and containers off fails the start; the agent never runs on
// the host instead.
func TestSandboxWithoutContainersFailsTheStart(t *testing.T) {
	l := launchInProject(t, true, "claude", model.PermissionAsk, func(c *config.Config) { c.Container.Enabled = false })
	if l.task.Status != model.TaskFailed || !strings.Contains(l.task.Error, "[container]") {
		t.Fatalf("task = %s %q", l.task.Status, l.task.Error)
	}
	if n := len(l.fake.startArgs()); n != 0 {
		t.Fatalf("%d agents started", n)
	}
	run := model.Run{ID: "run_x", Sandbox: &model.SandboxRecipe{}}
	if _, err := l.o.prepareRunScope(context.Background(), l.o.localHost(), l.task, run); !errors.Is(err, errSandboxNoEngine) {
		t.Fatalf("prepareRunScope = %v", err)
	}
}

// A repository can hold a link where the artifact folder goes; following it
// would make what it points at writable.
func TestSandboxRefusesALinkedArtifactFolder(t *testing.T) {
	r, err := sandboxRecipe(model.PermissionReadOnly, sandboxProject{}, sandboxTask{AgentKind: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	l := launchInProject(t, true, "claude", model.PermissionReadOnly, nil)
	work := filepath.Join(l.repo, artifacts.WorkDir)
	if err := os.RemoveAll(work); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), work); err != nil {
		t.Fatal(err)
	}
	run := l.run
	run.ID, run.Sandbox = "run_link", r
	if _, err := l.o.prepareRunScope(context.Background(), l.o.localHost(), l.task, run); err == nil || !strings.Contains(err.Error(), "not a folder") {
		t.Fatalf("prepareRunScope = %v", err)
	}
}

// A runner gets the recipe with the run's container and gateway; one that does
// not know recipes is refused.
func TestRunnerGetsTheSandboxRecipe(t *testing.T) {
	o, _, _ := newPhase3Test(t, func(c *config.Config) { c.Container.Enabled = true })
	recipe, err := sandboxRecipe(model.PermissionReadOnly, sandboxProject{}, sandboxTask{AgentKind: "claude"})
	if err != nil {
		t.Fatal(err)
	}
	fm := connectMachineRunner(t, o, "rnr_box", nil, runnerapi.FeatureContainer, runnerapi.FeatureSandbox, runnerapi.FeatureGitTask)
	var prepared runnerapi.ContainerPrepareRequest
	var gateway runnerapi.ContainerGatewayRequest
	fm.mux.HandleFunc("POST "+runnerapi.PathContainerPrepare, func(w http.ResponseWriter, r *http.Request) {
		if runnerapi.Decode(w, r, &prepared) {
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ContainerPrepareResponse{
				Engine: runnerapi.ContainerEngine{Name: "podman", Binary: "/usr/bin/podman"},
				Plan:   runnerapi.ContainerPlan{Image: "platform-agent:1", Kind: "builtin"},
				Opts:   []string{"run", "--rm", "--network", "none"}, Gateway: true,
			})
		}
	})
	fm.mux.HandleFunc("POST "+runnerapi.PathContainerGateway, func(w http.ResponseWriter, r *http.Request) {
		if runnerapi.Decode(w, r, &gateway) {
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ContainerGatewayResponse{})
		}
	})
	ctx := context.Background()
	task := model.Task{ID: "tsk_box", RunnerID: fm.id, RepoPath: "/runner/repo", AgentKind: transcript.AgentClaude}
	run := model.Run{ID: "run_box", TaskID: task.ID, RunnerID: fm.id, AgentKind: transcript.AgentClaude, Sandbox: recipe}
	scope, err := o.prepareRunScope(ctx, fm.host, task, run)
	if err != nil {
		t.Fatal(err)
	}
	if !sameJSON(prepared.Recipe, recipe) || prepared.Policy.Network != config.ContainerNetworkAllowlist {
		t.Fatalf("prepare request = %+v", prepared)
	}
	if err := o.admitRunnerGatewayToken(ctx, task, run, scope.Container, "plt_run_tok"); err != nil {
		t.Fatal(err)
	}
	if !sameJSON(gateway.Recipe, recipe) {
		t.Fatalf("gateway request = %+v", gateway)
	}

	for id, features := range map[string][]string{
		"rnr_old":   {runnerapi.FeatureContainer},
		"rnr_older": {runnerapi.FeatureContainer, runnerapi.FeatureSandbox},
	} {
		old := connectMachineRunner(t, o, id, nil, features...)
		task.RunnerID, run.RunnerID = old.id, old.id
		if _, err := o.prepareRunScope(ctx, old.host, task, run); err == nil || !strings.Contains(err.Error(), "update the runner") {
			t.Fatalf("a runner with only %v: %v", features, err)
		}
	}
}

// The context of a task in a switched project describes what its modes reach.
func TestSandboxNetworkContext(t *testing.T) {
	o, _, _ := newPhase3Test(t, func(c *config.Config) { c.Container.Allow = []string{"github.com"} })
	got := o.sandboxNetworkSection()
	for _, want := range []string{"## Network\n", "Read only: nothing more", "github.com", "Full auto: any host", artifacts.WorkDir} {
		if !strings.Contains(got, want) {
			t.Errorf("section lacks %q:\n%s", want, got)
		}
	}
}
