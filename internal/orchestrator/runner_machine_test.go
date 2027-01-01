//go:build unix

package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/runnersys"
	"deltaagent.app/delta-agent/internal/transcript"
	"deltaagent.app/delta-agent/internal/tunnel"
)

// fakeMachine is a runner whose machine operations act on temporary
// folders of this process: its data directory and its home.
type fakeMachine struct {
	id   string
	m    *runnersys.Machine
	mux  *http.ServeMux
	rc   *runnerConn
	host *host
}

// connectMachineRunner connects runner id with the machine operations
// (runnersys) and env as its facts' environment; features adds to the
// machine feature.
func connectMachineRunner(t *testing.T, o *Orchestrator, id string, env map[string]string, features ...string) *fakeMachine {
	t.Helper()
	m := &runnersys.Machine{DataDir: t.TempDir(), Home: t.TempDir()}
	mux := http.NewServeMux()
	m.Routes(mux)
	facts := m.Facts()
	facts.Env = env
	rc := &runnerConn{
		id:    id,
		hello: tunnel.Hello{ServerURL: "http://server.example:8789", Features: append([]string{runnerapi.FeatureMachine}, features...)},
		facts: &facts,
		api:   runnerapi.Client{HTTP: &http.Client{Transport: handlerTransport{mux}}},
		ctx:   context.Background(),
	}
	o.runnersMu.Lock()
	o.runnerConns[id] = rc
	o.runnersMu.Unlock()
	t.Cleanup(func() {
		o.runnersMu.Lock()
		delete(o.runnerConns, id)
		o.runnersMu.Unlock()
	})
	return &fakeMachine{id: id, m: m, mux: mux, rc: rc, host: &host{o: o, rc: rc}}
}

// fakeUserManager gives a runtime folder a systemd user manager's socket
// and puts a systemd-run that knows --expand-environment on PATH.
func fakeUserManager(t *testing.T) (runtimeDir, systemdRun string) {
	t.Helper()
	runtimeDir, err := os.MkdirTemp("", "xdg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runtimeDir) })
	if err := os.MkdirAll(filepath.Join(runtimeDir, "systemd"), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", filepath.Join(runtimeDir, "systemd", "private"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	bin := t.TempDir()
	systemdRun = filepath.Join(bin, "systemd-run")
	if err := os.WriteFile(systemdRun, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return runtimeDir, systemdRun
}

// A runner's task gets its memory scope there: the wrapper is written in
// the runner's data directory, runs the runner's systemd-run and the
// runner's own agent, and nothing is written on this machine.
func TestRunnerTaskScopeWrapper(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	runtimeDir, systemdRun := fakeUserManager(t)
	fm := connectMachineRunner(t, o, "rnr_scope", map[string]string{
		"XDG_RUNTIME_DIR": runtimeDir, "PATH": os.Getenv("PATH"),
	})
	task := model.Task{ID: "tsk_scope", RunnerID: fm.id, RepoPath: t.TempDir(), AgentKind: transcript.AgentClaude}
	run := model.Run{ID: "run_scope", TaskID: task.ID, RunnerID: fm.id, AgentKind: transcript.AgentClaude}

	scope, err := o.prepareRunScope(context.Background(), fm.host, task, run)
	if err != nil || scope == nil {
		t.Fatalf("prepareRunScope = %+v, %v", scope, err)
	}
	if !within(scope.Dir, fm.m.DataDir) || scope.Unit != taskScopeUnit(task.ID, run.ID) {
		t.Fatalf("scope = %+v; want it under the runner's data directory %s", scope, fm.m.DataDir)
	}
	body, err := os.ReadFile(filepath.Join(scope.Dir, "claude"))
	if err != nil {
		t.Fatal(err)
	}
	real, _ := lookAgentBinary("claude")
	for _, want := range []string{shellQuote(systemdRun), "--expand-environment=no", shellQuote(real), scope.Unit} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("wrapper lacks %q:\n%s", want, body)
		}
	}
	if _, err := os.Stat(filepath.Join(scope.Dir, taskScopeKeeperName)); err != nil {
		t.Fatalf("OOM rank keeper: %v", err)
	}
	if _, err := os.Stat(filepath.Join(o.conf().Storage.DataDir, "task-scope")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the server's data directory got a wrapper: %v", err)
	}
	if env := scope.PathEnv("/usr/bin"); !strings.HasPrefix(env, scope.Dir+string(os.PathListSeparator)) {
		t.Fatalf("PATH = %q", env)
	}

	// A runner without a user manager ranks its agents' descendants there,
	// as this machine does: the probe runs on the runner.
	stubTaskBoundTree(t, "/user.slice/session-1.scope", false)
	bare := connectMachineRunner(t, o, "rnr_bare", map[string]string{"PATH": os.Getenv("PATH")})
	task.RunnerID, run.RunnerID = bare.id, bare.id
	scope, err = o.prepareRunScope(context.Background(), bare.host, task, run)
	if err != nil || scope == nil || scope.Bound != boundRanks || scope.Unit != "" || !within(scope.Dir, bare.m.DataDir) {
		t.Fatalf("no user manager: scope = %+v, %v", scope, err)
	}
	if body, err := os.ReadFile(filepath.Join(scope.Dir, "claude")); err != nil || !strings.Contains(string(body), " 500 tree ") {
		t.Fatalf("no user manager: wrapper does not rank by tree (%v):\n%s", err, body)
	}
	// Task scopes off: no wrapper at all.
	setConfig(o, func(c *config.Config) { c.TaskScope.Enabled = boolp(false) })
	if scope, err := o.prepareRunScope(context.Background(), bare.host, task, run); err != nil || scope != nil {
		t.Fatalf("task scopes off: scope = %+v, %v", scope, err)
	}
	// A runner of an older build gets none either.
	if scope, err := o.prepareRunScope(context.Background(), nil, task, run); err != nil || scope != nil {
		t.Fatalf("an older runner: scope = %+v, %v", scope, err)
	}
}

// A runner's task gets its connections and Claude's MCP tool hook there.
func TestRunnerMCPFilesAndToolHook(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	fm := connectMachineRunner(t, o, "rnr_mcp", nil)
	ctx := context.Background()

	path, err := o.writeMCPFile(ctx, fm.host, "prj_1", claudeMCPFile, map[string]any{"mcpServers": map[string]any{"gh": map[string]any{"command": "gh-mcp"}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if !within(path, fm.m.DataDir) {
		t.Fatalf("MCP file %s is not in the runner's data directory", path)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("MCP file: %v, %v", info, err)
	}
	var doc map[string]any
	if raw, _ := os.ReadFile(path); json.Unmarshal(raw, &doc) != nil || doc["mcpServers"] == nil {
		t.Fatalf("MCP file holds %v", doc)
	}
	// An empty configuration rewrites the file that is there, and writes
	// none where there is none.
	if path, err := o.writeMCPFile(ctx, fm.host, "prj_1", claudeMCPFile, map[string]any{"mcpServers": map[string]any{}}, true); err != nil || path != "" {
		t.Fatalf("empty: %q, %v", path, err)
	}
	if path, err := o.writeMCPFile(ctx, fm.host, "prj_2", claudeMCPFile, map[string]any{}, true); err != nil || path != "" {
		t.Fatalf("empty and new: %q, %v", path, err)
	}
	if dir, _ := o.connectionsDirOn(fm.host, "prj_2"); dirExists(dir) {
		t.Fatalf("an empty configuration made %s", dir)
	}

	run := model.Run{ID: "run_hook", RunnerID: fm.id, AgentKind: transcript.AgentClaude, PermissionMode: model.PermissionAsk}
	args := o.claudeToolHookArgsOn(ctx, fm.host, run, nil)
	if settings, ok := strings.CutPrefix(strings.Join(args, " "), "--settings="); len(args) != 1 || !ok || !within(settings, fm.m.DataDir) {
		t.Fatalf("hook args = %q", args)
	}
	records := o.toolCallRecordsOn(fm.host, run.ID)
	if !dirExists(records) {
		t.Fatalf("record folder %s missing", records)
	}
	hook, err := os.ReadFile(filepath.Join(filepath.Dir(records), toolHookScript))
	if err != nil || !strings.Contains(string(hook), records) {
		t.Fatalf("hook = %q, %v", hook, err)
	}
	if src := o.runLogOf(run); src.runner != fm.id || src.calls != records {
		t.Fatalf("runLogOf = %+v", src)
	}
}

// The sweep removes the record folder of a runner's run that ended.
func TestRunnerToolCallSweep(t *testing.T) {
	o, st, _ := newPhase3Test(t, nil)
	fm := connectMachineRunner(t, o, "rnr_sweep", nil)
	ctx := context.Background()
	createRunnerTask(t, st, "tsk_sw", fm.id, "/srv/repo", model.TaskReview, time.Now())
	now := time.Now().UTC()
	if err := st.CreateRun(ctx, model.Run{ID: "run_sw", TaskID: "tsk_sw", Attempt: 1, AgentKind: "claude",
		RunnerID: fm.id, HerdrSession: runnerSession(fm.id),
		Status: model.RunEnded, StartedAt: now, LastActivityAt: now, EndedAt: &now}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.writeToolHook(ctx, fm.host, "run_sw", nil); err != nil {
		t.Fatal(err)
	}
	dir, _ := o.toolCallsDirOn(fm.host, "run_sw")
	if !dirExists(dir) {
		t.Fatal("no record folder to sweep")
	}
	o.sweepToolCalls(ctx)
	if dirExists(dir) {
		t.Fatalf("the ended run's folder %s is still there", dir)
	}
}

// A Claude account added on the server is its folder of the same name
// under the runner's home; one the runner has not signed in fails the
// start unless Delta Agent holds its sign-in.
func TestRunnerClaudeAccountFolder(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	fm := connectMachineRunner(t, o, "rnr_acct", nil)
	ctx := context.Background()
	home, _ := os.UserHomeDir()
	task := model.Task{
		ID: "tsk_acct", RunnerID: fm.id, AgentKind: transcript.AgentClaude,
		AgentAccount: "work", AgentConfigDir: filepath.Join(home, ".claude-work"),
	}
	run := model.Run{ID: "run_acct", RunnerID: fm.id, AgentKind: transcript.AgentClaude}

	if _, err := o.runAgentEnvOn(ctx, fm.host, task, run, "plt_run_x", false); err == nil ||
		!strings.Contains(err.Error(), filepath.Join(fm.m.Home, ".claude-work")) {
		t.Fatalf("an account the runner lacks: %v", err)
	}
	env, err := o.runAgentEnvOn(ctx, fm.host, task, run, "plt_run_x", true)
	if err != nil || env[claudeConfigDirEnvName] != "" {
		t.Fatalf("a held sign-in: env %v, %v", env, err)
	}
	if err := os.Mkdir(filepath.Join(fm.m.Home, ".claude-work"), 0o700); err != nil {
		t.Fatal(err)
	}
	env, err = o.runAgentEnvOn(ctx, fm.host, task, run, "plt_run_x", false)
	if err != nil || env[claudeConfigDirEnvName] != filepath.Join(fm.m.Home, ".claude-work") {
		t.Fatalf("the runner's account folder: env %v, %v", env, err)
	}
	if env[envPlatformURL] != "http://server.example:8789" || env[envPlatformToken] != "plt_run_x" {
		t.Fatalf("API env = %v", env)
	}
	var ref runnerapi.RunRef
	if !o.locateRunnerLogs(ctx, task, run, &ref) || ref.ConfigDir != filepath.Join(fm.m.Home, ".claude-work") || ref.Home != "" {
		t.Fatalf("logs located at %+v", ref)
	}

	// The default account is the runner's own ~/.claude.
	task.AgentAccount, task.AgentConfigDir = "", ""
	if env, err := o.runAgentEnvOn(ctx, fm.host, task, run, "plt_run_x", false); err != nil || env[claudeConfigDirEnvName] != "" {
		t.Fatalf("the default account: env %v, %v", env, err)
	}
}

// Claude's onboarding is marked done in the runner's config file.
func TestRunnerSeedsClaudeOnboarding(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	fm := connectMachineRunner(t, o, "rnr_seed", nil)
	ctx := context.Background()
	path := o.claudeRunConfigFileOn(fm.host, map[string]string{})
	if path != filepath.Join(fm.m.Home, claudeGlobalConfigName) {
		t.Fatalf("config file = %s", path)
	}
	if err := os.WriteFile(path, []byte(`{"theme":"dark"}`), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := o.seedClaudeOnboardingOn(ctx, fm.host, path); err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	raw, _ := os.ReadFile(path)
	if json.Unmarshal(raw, &doc) != nil || doc["hasCompletedOnboarding"] != true || doc["theme"] != "dark" {
		t.Fatalf("seeded %s", raw)
	}
	if info, _ := os.Stat(path); info.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v; want the file's own", info.Mode().Perm())
	}
}

// The open calls of a runner's run are read on the runner, and a log not
// there yet reads as one without the call.
func TestRunnerPendingReads(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	fm := connectMachineRunner(t, o, "rnr_pend", nil)
	var asked runnerapi.PendingRequest
	answer := runnerapi.PendingResponse{Commands: []transcript.PendingCall{{ID: "toolu_1", Command: "make test"}}}
	missing := false
	fm.mux.HandleFunc("POST "+runnerapi.PathTranscriptPending, func(w http.ResponseWriter, r *http.Request) {
		if !runnerapi.Decode(w, r, &asked) {
			return
		}
		if missing {
			runnerapi.WriteError(w, http.StatusNotFound, runnerapi.CodeNoTranscript, "not yet")
			return
		}
		runnerapi.WriteJSON(w, http.StatusOK, answer)
	})
	src := runLog{kind: transcript.AgentClaude, path: "/runner/log.jsonl", session: "s", runner: fm.id}
	calls, err := o.pendingCommands(context.Background(), src)
	if err != nil || len(calls) != 1 || calls[0].Command != "make test" {
		t.Fatalf("pending = %+v, %v", calls, err)
	}
	if asked.What != runnerapi.PendingCommands || asked.Path != src.path || asked.Session != "s" {
		t.Fatalf("asked %+v", asked)
	}
	missing = true
	if _, err := o.pendingCommands(context.Background(), src); !errors.Is(logReadError(err), errNotLogged) {
		t.Fatalf("a log not there yet: %v", err)
	}
	if !o.runnerReadsLogs(fm.id) {
		t.Fatal("a runner with the machine operations does not read its logs")
	}
	if o.runnerReadsLogs("rnr_away") {
		t.Fatal("a runner that is away reads its logs")
	}
}

// A runner with the machine operations starts what phase 1 refused; one
// of an older build still refuses it, and a start target is refused on
// either.
func TestRefuseRunnerStartByBuild(t *testing.T) {
	o, _, _ := newPhase3Test(t, func(c *config.Config) {
		c.AgentUser.Name = "platform-agent"
	})
	fm := connectMachineRunner(t, o, "rnr_new", nil)
	connectFakeRunner(t, o, "rnr_old")
	o.runnersMu.Lock()
	o.runnerConns["rnr_old"].hello = tunnel.Hello{}
	o.runnersMu.Unlock()
	ctx := context.Background()
	task := model.Task{ID: "tsk_r", RunnerID: fm.id, AgentKind: transcript.AgentOpenCode, AgentModel: "openai/gpt-5"}
	if err := o.refuseRunnerStart(ctx, task); err != nil {
		t.Fatalf("a runner with the machine operations: %v", err)
	}
	task.RunnerID = "rnr_old"
	if err := o.refuseRunnerStart(ctx, task); err == nil || !strings.Contains(err.Error(), "update the runner") {
		t.Fatalf("a runner of an older build: %v", err)
	}
}

// An OpenCode model choice makes its session through the runner's own
// `opencode api`, in the task's folder there.
func TestRunnerOpenCodeSession(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	fm := connectMachineRunner(t, o, "rnr_oc", nil)
	bin := t.TempDir()
	argsFile := filepath.Join(bin, "args")
	script := "#!/bin/sh\nprintf '%s\\n' \"$PWD\" \"$@\" > " + shellQuote(argsFile) + "\n" +
		`printf '{"data":{"id":"ses_runner1","location":{"directory":"%s"}}}' "$PWD"` + "\n"
	if err := os.WriteFile(filepath.Join(bin, "opencode"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id, err := o.createOpenCodeSession(context.Background(), fm.host, dir, "openai/gpt-5", "high")
	if err != nil || id != "ses_runner1" {
		t.Fatalf("createOpenCodeSession = %q, %v", id, err)
	}
	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) < 4 || lines[0] != dir || lines[1] != "api" || lines[2] != "session.create" ||
		!strings.Contains(lines[4], `"providerID":"openai"`) || !strings.Contains(lines[4], `"variant":"high"`) {
		t.Fatalf("opencode ran with %q", lines)
	}
}

// An agent user on a runner is an account of the runner's, never the
// runner's own user.
func TestRunnerAgentUserIsTheRunnersAccount(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	fm := connectMachineRunner(t, o, "rnr_au", nil)
	me, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	cfg := *o.conf()
	cfg.AgentUser.Name = me.Username
	o.cfg.Store(&cfg)
	want := "is the runner's own user"
	if me.Uid == "0" {
		want = "is root" // refused first: CI images run the tests as root
	}
	if _, err := o.agentUserOn(context.Background(), fm.host); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("the runner's own user as the agent user: %v, want %q", err, want)
	}
	cfg.AgentUser.Name = "platform-no-such-agent"
	o.cfg.Store(&cfg)
	if _, err := o.agentUserOn(context.Background(), fm.host); err == nil {
		t.Fatal("an account the runner does not have was accepted")
	}
}

// A runner's task in a container: the runner prepares the container under
// the server's policy, the server writes the wrapper there from the
// engine's options, the image is checked, then built with the registry
// logins, the gateway admits the run's token, and a stop removes the
// container and its gateway.
func TestRunnerContainerLaunch(t *testing.T) {
	o, _, _ := newPhase3Test(t, func(c *config.Config) {
		c.Container.Enabled = true
		c.Container.Network = config.ContainerNetworkAllowlist
		c.Container.Allow = []string{"github.com"}
	})
	fm := connectMachineRunner(t, o, "rnr_ctr", nil, runnerapi.FeatureContainer)
	var (
		prepared runnerapi.ContainerPrepareRequest
		images   []runnerapi.ContainerImageRequest
		gateway  runnerapi.ContainerGatewayRequest
		removed  = make(chan runnerapi.ContainerRemoveRequest, 1)
	)
	fm.mux.HandleFunc("POST "+runnerapi.PathContainerPrepare, func(w http.ResponseWriter, r *http.Request) {
		if runnerapi.Decode(w, r, &prepared) {
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ContainerPrepareResponse{
				Engine:  runnerapi.ContainerEngine{Name: "podman", Binary: "/usr/bin/podman"},
				Plan:    runnerapi.ContainerPlan{Image: "platform-agent:1", Kind: "builtin"},
				Opts:    []string{"run", "--rm", "-it", "--network", "none"},
				Gateway: true,
			})
		}
	})
	fm.mux.HandleFunc("POST "+runnerapi.PathContainerImage, func(w http.ResponseWriter, r *http.Request) {
		var in runnerapi.ContainerImageRequest
		if runnerapi.Decode(w, r, &in) {
			images = append(images, in)
			out := runnerapi.ContainerImageResponse{Status: "missing", Took: 3 * time.Second}
			runnerapi.WriteJSON(w, http.StatusOK, out)
		}
	})
	fm.mux.HandleFunc("POST "+runnerapi.PathContainerGateway, func(w http.ResponseWriter, r *http.Request) {
		if runnerapi.Decode(w, r, &gateway) {
			runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ContainerGatewayResponse{})
		}
	})
	fm.mux.HandleFunc("POST "+runnerapi.PathContainerRemove, func(w http.ResponseWriter, r *http.Request) {
		var in runnerapi.ContainerRemoveRequest
		if runnerapi.Decode(w, r, &in) {
			removed <- in
			runnerapi.WriteJSON(w, http.StatusOK, struct{}{})
		}
	})
	ctx := context.Background()
	task := model.Task{ID: "tsk_ctr", RunnerID: fm.id, RepoPath: "/runner/repo", AgentKind: transcript.AgentClaude}
	run := model.Run{ID: "run_ctr", TaskID: task.ID, RunnerID: fm.id, AgentKind: transcript.AgentClaude}

	scope, err := o.prepareRunScope(ctx, fm.host, task, run)
	if err != nil || scope == nil || scope.Container == nil {
		t.Fatalf("prepareRunScope = %+v, %v", scope, err)
	}
	p := prepared.Policy
	if p.Network != config.ContainerNetworkAllowlist || len(p.Allow) != 1 || !within(p.Home, fm.m.DataDir) ||
		p.Instance != containerInstance(o.conf().Storage.DataDir) || p.Memory == "" {
		t.Fatalf("policy sent = %+v", p)
	}
	if prepared.Name != containerName(run.ID) || prepared.Cwd != "/runner/repo" || prepared.Labels["dev.platform.run"] != run.ID {
		t.Fatalf("prepare request = %+v", prepared)
	}
	if !within(scope.Dir, fm.m.DataDir) || scope.Container.APIURL != container.GatewayURL() {
		t.Fatalf("scope = %+v", scope)
	}
	body, err := os.ReadFile(filepath.Join(scope.Dir, "claude"))
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(scope.Dir, ".container", "claude")
	if !strings.Contains(string(body), "exec "+shellQuote(link)+" 'run' '--rm' '-it' '--network' 'none'") ||
		!strings.Contains(string(body), "'platform-agent:1'") {
		t.Fatalf("wrapper:\n%s", body)
	}
	if target, err := os.Readlink(link); err != nil || target != "/usr/bin/podman" {
		t.Fatalf("engine link = %q, %v", target, err)
	}
	if prepared.StdinOnly {
		t.Fatal("a terminal app got a container without a terminal")
	}
	structured := run
	structured.Transport = model.TransportAppServer
	if _, err := o.prepareRunScope(ctx, fm.host, task, structured); err != nil || !prepared.StdinOnly {
		t.Fatalf("a structured run's container: stdin only %v, %v", prepared.StdinOnly, err)
	}

	if err := o.ensureContainerImage(ctx, task.ID, run.ID, scope.Container); err != nil {
		t.Fatal(err)
	}
	if len(images) != 2 || !images[0].Check || images[1].Check {
		t.Fatalf("image requests = %+v; want a check, then a build", images)
	}
	if err := o.admitRunnerGatewayToken(ctx, task, run, scope.Container, "plt_run_tok"); err != nil {
		t.Fatal(err)
	}
	if gateway.RunID != run.ID || gateway.TokenSHA256 != hashRunToken("plt_run_tok") {
		t.Fatalf("gateway request = %+v", gateway)
	}

	o.removeRunContainerOf(run)
	select {
	case in := <-removed:
		if len(in.Names) != 1 || in.Names[0] != containerName(run.ID) || len(in.Gateways) != 1 || in.Gateways[0] != run.ID {
			t.Fatalf("remove request = %+v", in)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stopped run's container was not removed on its runner")
	}

	// A runner without the container operations refuses the start.
	plain := connectMachineRunner(t, o, "rnr_plain", nil)
	task.RunnerID, run.RunnerID = plain.id, plain.id
	if _, err := o.prepareRunScope(ctx, plain.host, task, run); err == nil || !strings.Contains(err.Error(), "update the runner") {
		t.Fatalf("a runner without containers: %v", err)
	}
}

// Under [container] or [agent_user] a check on a runner of an older build,
// which runs checks only as its own user, fails with the reason and never
// runs there unconfined; a plain check still runs there.
func TestRunnerChecksKeepThisMachinesIsolation(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	runnerID, _ := connectTestRunner(t, o, "box", func(h *tunnel.Hello) {
		h.Features = slices.DeleteFunc(h.Features, func(f string) bool { return f == runnerapi.FeatureCheckIsolation })
	})
	repo := newGitRepo(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "remote", Path: t.TempDir(), RunnerID: runnerID, RunnerPath: repo})
	if err != nil {
		t.Fatal(err)
	}
	runnerWorktreeTask(t, o, project.ID, runnerID, "tsk_riso", repo)
	marker := filepath.Join(t.TempDir(), "ran")
	createCheck(t, o, project.ID, "touch", "touch "+shellQuote(marker), testCheckTimeoutSeconds, false)

	for _, tc := range []struct {
		name  string
		set   func(*config.Config)
		where string
	}{
		{"container", func(c *config.Config) { c.Container.Enabled = true }, "in a container"},
		{"agent user", func(c *config.Config) { c.AgentUser.Name = "platform-agent" }, "as the agent user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := *o.conf()
			cfg := before
			tc.set(&cfg)
			o.cfg.Store(&cfg)
			t.Cleanup(func() { o.cfg.Store(&before) })
			if _, err := o.RunChecks(ctx, "tsk_riso", RunChecksInput{}); err != nil {
				t.Fatalf("RunChecks: %v", err)
			}
			runs := waitChecks(t, st, "tsk_riso", func(rs []model.CheckRun) bool {
				return len(rs) > 0 && !rs[len(rs)-1].Status.Pending()
			})
			r := runs[len(runs)-1]
			if r.Status != model.CheckError || !strings.Contains(r.Reason, "cannot start "+tc.where+" on runner box") ||
				!strings.Contains(r.Reason, "update Delta Agent there") {
				t.Fatalf("check = %+v; want an error saying it cannot start %s", r, tc.where)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Fatal("the check ran on the runner as its own user")
			}
		})
	}
	if _, err := o.RunChecks(ctx, "tsk_riso", RunChecksInput{}); err != nil {
		t.Fatalf("RunChecks: %v", err)
	}
	waitChecks(t, st, "tsk_riso", allStatus(model.CheckPassed, 1))
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("a plain check did not run on the older runner: %v", err)
	}
}
