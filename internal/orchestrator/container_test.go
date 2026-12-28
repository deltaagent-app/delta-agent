//go:build unix

package orchestrator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/model"
)

// fakeEngine is a docker stand-in: it logs every call to <dir>/calls, prints
// <dir>/ps for `ps`, and succeeds at everything else. A run prints its
// argv, one per line, unless its arguments contain the text in <dir>/fail:
// then it prints bubblewrap's namespace error and fails.
type fakeEngine struct {
	dir string
	bin string
}

func newFakeEngine(t *testing.T) *fakeEngine {
	t.Helper()
	// The fake runs containers on this machine: the gateway's socket is
	// mounted, unless a test asks for the relay.
	t.Setenv(container.TransportEnv, container.TransportSocket)
	dir := t.TempDir()
	bin := filepath.Join(dir, "docker")
	fail := shellQuote(filepath.Join(dir, "fail"))
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$*\" >>" + shellQuote(filepath.Join(dir, "calls")) + "\n" +
		"case \"$1\" in\n" +
		"  ps) cat " + shellQuote(filepath.Join(dir, "ps")) + " 2>/dev/null;;\n" +
		"  volume) if [ \"$2\" = ls ]; then cat " + shellQuote(filepath.Join(dir, "volumes")) + " 2>/dev/null; fi; true;;\n" +
		"  container) [ \"$2\" = inspect ] && cat " + shellQuote(filepath.Join(dir, "relay")) + " 2>/dev/null;;\n" +
		"  image) case \"$*\" in *" + container.LabelFeatures + "*) cat " + shellQuote(filepath.Join(dir, "features-label")) + " 2>/dev/null;; esac;;\n" +
		"  run) if [ -f " + fail + " ] && case \"$*\" in *\"$(cat " + fail + ")\"*) true;; *) false;; esac; then\n" +
		"      echo 'bwrap: No permissions to create a new namespace' >&2; exit 1\n" +
		"    fi\n" +
		"    printf '%s\\n' \"$@\";;\n" +
		"esac\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return &fakeEngine{dir: dir, bin: bin}
}

func (f *fakeEngine) calls(t *testing.T) []string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(f.dir, "calls"))
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// stubContainerRuntime makes containerFind answer rt (or err).
func stubContainerRuntime(t *testing.T, rt container.Runtime, err error) {
	t.Helper()
	old := containerFind
	t.Cleanup(func() { containerFind = old })
	containerFind = func(context.Context, string) (container.Runtime, error) { return rt, err }
}

// With [container] enabled the run's wrapper starts the agent in a container
// through a link named after the agent, with the workspace and the git
// directory mounted at their own paths (hooks and config read-only), the
// container home as $HOME, the run's environment by name, and the task
// scope's memory limits. No systemd scope is started.
func TestStartInContainer(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	eng := newFakeEngine(t)
	stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: eng.bin}, nil)
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, containerConfig(t, dataDir))
	fake.mu.Lock()
	fake.shell = "bash"
	fake.mu.Unlock()
	if err := st.CreateTask(context.Background(), model.Task{ID: "tsk_ctr", Title: "c", Prompt: "do", RepoPath: repo,
		AgentKind: "claude", Status: model.TaskQueued, AgentConfigDir: "/home/me/.claude-work"}); err != nil {
		t.Fatal(err)
	}

	view, err := o.StartTask(context.Background(), "tsk_ctr")
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if view.Task.Status == model.TaskFailed {
		t.Fatalf("start failed: %+v", view.Task)
	}
	runs, err := st.ListRuns(context.Background(), "tsk_ctr")
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	runID := runs[0].ID
	dir := filepath.Join(dataDir, "task-scope", "tsk_ctr", "bin")
	body, err := os.ReadFile(filepath.Join(dir, "claude"))
	if err != nil {
		t.Fatalf("read wrapper: %v", err)
	}
	link := filepath.Join(dir, ".container", "claude")
	if target, err := os.Readlink(link); err != nil || target != eng.bin {
		t.Fatalf("engine link %s -> %q, %v; want %s", link, target, err, eng.bin)
	}
	home := filepath.Join(dataDir, "container-home")
	gitDir := filepath.Join(repo, ".git")
	for _, want := range []string{
		"exec " + shellQuote(link) + " 'run' '--rm' '--init' '-i' '-t' '--name' 'platform-" + runID + "'",
		// The built-in image names no groups: the agent runs as uid:gid.
		"'--user' " + shellQuote(strconv.Itoa(os.Getuid())+":"+strconv.Itoa(os.Getgid())),
		"'--memory' '6G' '--memory-reservation' '4G' '--memory-swap' '7516192768'",
		"'--workdir' " + shellQuote(repo),
		"'--env' " + shellQuote("HOME="+home),
		"'--env' 'TERM'",
		"'--env' 'CLAUDE_CODE_TMPDIR=/var/tmp'",
		"'--mount' " + shellQuote("type=bind,source="+repo+",target="+repo),
		"'--mount' " + shellQuote("type=bind,source="+filepath.Join(gitDir, "hooks")+",target="+filepath.Join(gitDir, "hooks")+",readonly"),
		"'--mount' " + shellQuote("type=bind,source="+filepath.Join(gitDir, "config")+",target="+filepath.Join(gitDir, "config")+",readonly"),
		"'--mount' " + shellQuote("type=bind,source="+home+",target="+home),
		"'--mount' " + shellQuote("type=bind,source="+filepath.Join(dataDir, "container", "passwd")+",target=/etc/passwd,readonly"),
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("wrapper missing %q:\n%s", want, body)
		}
	}
	// On the full network (Linux) the agent reaches Delta Agent's API through
	// its run's gateway: the gateway's folder is mounted, the relay starts
	// before the agent, and DELTA_AGENT_URL names it. The engine's network is
	// its default one.
	gateway := o.containerGatewayMode() == gatewayFull
	command := " $platform_e " + shellQuote(container.BuiltinImage()) + " 'claude' \"$@\""
	if gateway {
		gwDir := filepath.Join(dataDir, "container", "gw", runID)
		command = " $platform_e " + shellQuote(container.BuiltinImage()) + " '/bin/sh' '-c' "
		for _, want := range []string{
			"'--mount' " + shellQuote("type=bind,source="+gwDir+",target=/run/platform,readonly"),
			"UNIX-CONNECT:/run/platform/gw.sock",
			`exec "$0" "$@"' 'claude' "$@"`,
		} {
			if !strings.Contains(string(body), want) {
				t.Errorf("wrapper missing %q:\n%s", want, body)
			}
		}
		if info, err := os.Stat(filepath.Join(gwDir, container.GatewaySocket)); err != nil || info.Mode()&os.ModeSocket == 0 {
			t.Errorf("gateway socket = %v, %v; want a listening socket", info, err)
		}
	}
	if !strings.Contains(string(body), command) {
		t.Errorf("wrapper missing %q:\n%s", command, body)
	}
	if strings.Contains(string(body), "'--network'") || strings.Contains(string(body), "HTTPS_PROXY") {
		t.Errorf("full network container has a network option or a proxy:\n%s", body)
	}
	if strings.Contains(string(body), "systemd-run") {
		t.Errorf("container wrapper starts a systemd scope:\n%s", body)
	}
	// Claude with its own settings does not sandbox its commands: the
	// container keeps the engine's seccomp profile and masked /proc.
	if strings.Contains(string(body), "seccomp=") || strings.Contains(string(body), "systempaths") {
		t.Errorf("container relaxed for a run without a CLI sandbox:\n%s", body)
	}
	if info, err := os.Stat(home); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("container home = %v, %v; want a 0700 folder", info, err)
	}

	envs := fake.workspaceEnvs()
	if len(envs) != 1 {
		t.Fatalf("workspace envs = %d", len(envs))
	}
	env := envs[0]
	if _, ok := env["CLAUDE_CONFIG_DIR"]; ok {
		t.Errorf("CLAUDE_CONFIG_DIR passed into a container: %q", env["CLAUDE_CONFIG_DIR"])
	}
	if !strings.HasPrefix(env["PATH"], dir+string(os.PathListSeparator)) {
		t.Errorf("PATH = %q, want the wrapper first", env["PATH"])
	}
	keep := strings.Split(env[envPlatformAgentEnv], ",")
	for _, want := range []string{envPlatformToken, envPlatformURL, envPlatformTask} {
		if !containsString(keep, want) {
			t.Errorf("%s = %q, missing %s", envPlatformAgentEnv, env[envPlatformAgentEnv], want)
		}
	}
	if _, ok := env[envPlatformTaskScope]; ok {
		t.Errorf("%s set for a container run", envPlatformTaskScope)
	}
	if gateway && env[envPlatformURL] != container.GatewayURL() {
		t.Errorf("%s = %q, want the gateway %s", envPlatformURL, env[envPlatformURL], container.GatewayURL())
	}
	// The image was checked before the agent was typed.
	if calls := eng.calls(t); len(calls) == 0 || !strings.HasPrefix(calls[0], "image inspect") {
		t.Errorf("engine calls = %q, want an image check", calls)
	}
	events, err := st.ListEvents(context.Background(), "tsk_ctr", 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range events {
		if ev.Type == "run.starting" && ev.Payload["container"] == "platform-"+runID {
			found = true
			if gateway && ev.Payload["container_gateway"] != gatewayFull {
				t.Errorf("run.starting container_gateway = %v, want full", ev.Payload["container_gateway"])
			}
		}
	}
	if !found {
		t.Errorf("run.starting does not name the container: %+v", events)
	}
	if calls := fake.paneCallLog(); len(calls) == 0 || calls[len(calls)-1] != "agent.start" {
		t.Fatalf("pane calls = %q", calls)
	}
}

// In a container the task's chosen account applies through its held
// token: the run gets that account's token by name, never in the wrapper,
// and the container home is marked onboarded.
func TestStartInContainerWithHeldAccountToken(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	eng := newFakeEngine(t)
	stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: eng.bin}, nil)
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, containerConfig(t, dataDir))
	fake.mu.Lock()
	fake.shell = "bash"
	fake.mu.Unlock()
	ctx := context.Background()
	work, err := o.CreateClaudeAccount(ctx, ClaudeAccountInput{Label: "Work", ConfigDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for account, token := range map[string]string{"default": heldClaudeToken, work.ID: heldClaudeWorkToken} {
		if _, err := o.SetAgentLogin(ctx, AgentLoginInput{Kind: "claude", Account: account, Method: model.LoginOAuthToken, Value: token}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.CreateTask(ctx, model.Task{ID: "tsk_ctr_held", Title: "c", Prompt: "do", RepoPath: repo,
		AgentKind: "claude", AgentAccount: work.ID, AgentConfigDir: work.ConfigDir, Status: model.TaskQueued}); err != nil {
		t.Fatal(err)
	}
	view, err := o.StartTask(ctx, "tsk_ctr_held")
	if err != nil || view.Task.Status == model.TaskFailed {
		t.Fatalf("StartTask = %+v, %v", view.Task, err)
	}
	env := fake.workspaceEnvs()[0]
	if env[envClaudeOAuthToken] != heldClaudeWorkToken {
		t.Fatalf("%s is not the work account's token", envClaudeOAuthToken)
	}
	if _, ok := env["CLAUDE_CONFIG_DIR"]; ok {
		t.Errorf("CLAUDE_CONFIG_DIR passed into a container")
	}
	if keep := strings.Split(env[envPlatformAgentEnv], ","); !containsString(keep, envClaudeOAuthToken) {
		t.Errorf("%s = %q, missing %s", envPlatformAgentEnv, env[envPlatformAgentEnv], envClaudeOAuthToken)
	}
	for _, secret := range []string{heldClaudeToken, heldClaudeWorkToken} {
		assertNowhere(t, secret, st, "tsk_ctr_held", fake, filepath.Join(dataDir, "task-scope"))
	}
	for _, call := range eng.calls(t) {
		if containsValue(heldClaudeWorkToken, call) {
			t.Errorf("an engine command line carries the credential: %q", call)
		}
	}
	b, err := os.ReadFile(filepath.Join(dataDir, "container-home", ".claude.json"))
	if err != nil || !strings.Contains(string(b), `"hasCompletedOnboarding": true`) {
		t.Fatalf("container home .claude.json = %s, %v", b, err)
	}
}

// A Sandboxed Claude task's container lets Claude's bubblewrap sandbox run
// inside it (the sandbox seccomp profile, /proc unmasked), and before the
// agent is typed a probe container with the same options proves bubblewrap
// and socat work there.
func TestStartInContainerSandbox(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	eng := newFakeEngine(t)
	stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: eng.bin}, nil)
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, containerConfig(t, dataDir))
	fake.mu.Lock()
	fake.shell = "bash"
	fake.mu.Unlock()
	createModeTask(t, o, "tsk_sbx", repo, "claude", model.PermissionSandbox)

	view, err := o.StartTask(context.Background(), "tsk_sbx")
	if err != nil || view.Task.Status == model.TaskFailed {
		t.Fatalf("StartTask = %+v, %v", view, err)
	}
	profile := filepath.Join(dataDir, "container", container.SandboxProfileName)
	if got, err := os.ReadFile(profile); err != nil || string(got) != string(container.SandboxSeccompProfile()) {
		t.Fatalf("seccomp profile = %q, %v", got, err)
	}
	body, err := os.ReadFile(filepath.Join(dataDir, "task-scope", "tsk_sbx", "bin", "claude"))
	if err != nil {
		t.Fatal(err)
	}
	want := "'--security-opt' 'no-new-privileges' '--cap-drop' 'ALL' '--security-opt' " +
		shellQuote("seccomp="+profile) + " '--security-opt' 'systempaths=unconfined'"
	if !strings.Contains(string(body), want) {
		t.Errorf("wrapper lacks %s:\n%s", want, body)
	}

	var probe string
	for _, c := range eng.calls(t) {
		if strings.HasPrefix(c, "run ") && strings.Contains(c, "bwrap") {
			probe = c
		}
	}
	for _, want := range []string{"seccomp=" + profile, "systempaths=unconfined", "--cap-drop ALL",
		container.BuiltinImage() + " /bin/sh -c "} {
		if !strings.Contains(probe, want) {
			t.Errorf("sandbox probe %q lacks %q (calls %q)", probe, want, eng.calls(t))
		}
	}
	events, err := st.ListEvents(context.Background(), "tsk_sbx", 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, ev := range events {
		if ev.Type == "run.starting" && ev.Payload["container_sandbox"] == true {
			found = true
		}
	}
	if !found {
		t.Errorf("run.starting does not say the container runs a CLI sandbox: %+v", events)
	}
}

// When the agent's sandbox cannot run in the container, the start fails
// with bubblewrap's reason before a workspace exists, instead of the agent
// starting and failing every command.
func TestStartInContainerSandboxFailsWhenBubblewrapCannotRun(t *testing.T) {
	eng := newFakeEngine(t)
	stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: eng.bin}, nil)
	if err := os.WriteFile(filepath.Join(eng.dir, "fail"), []byte("bwrap"), 0o644); err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, _, fake := newPhase3Test(t, containerConfig(t, dataDir))
	fake.mu.Lock()
	fake.shell = "bash"
	fake.mu.Unlock()
	createModeTask(t, o, "tsk_sbxfail", repo, "claude", model.PermissionSandbox)

	if _, err := o.StartTask(context.Background(), "tsk_sbxfail"); err == nil {
		t.Fatal("StartTask succeeded")
	}
	view, err := o.GetTask(context.Background(), "tsk_sbxfail")
	if err != nil || view.Task.Status != model.TaskFailed {
		t.Fatalf("task = %+v, %v; want failed", view, err)
	}
	for _, want := range []string{"container sandbox", "Claude Code", "bubblewrap", "No permissions to create a new namespace"} {
		if !strings.Contains(view.Task.Error, want) {
			t.Errorf("error %q lacks %q", view.Task.Error, want)
		}
	}
	if n := len(fake.workspaceEnvs()); n != 0 {
		t.Fatalf("workspace created %d times", n)
	}
}

// Codex's probe is its own sandbox command, run with the agent's binary
// name. A pass is cached per engine, image and agent; a failure is not.
func TestEnsureContainerSandboxProbesCodexAndCaches(t *testing.T) {
	eng := newFakeEngine(t)
	rt := container.Runtime{Name: container.Docker, Binary: eng.bin}
	stubContainerRuntime(t, rt, nil)
	dataDir := t.TempDir()
	o, _, _ := newPhase3Test(t, containerConfig(t, dataDir))
	var probes []string
	old := containerOutput
	t.Cleanup(func() { containerOutput = old })
	fail := false
	containerOutput = func(_ context.Context, _ string, args ...string) ([]byte, error) {
		probes = append(probes, strings.Join(args, " "))
		if fail {
			return nil, errors.New("exit status 1: bwrap: No permissions to create a new namespace")
		}
		return nil, nil
	}
	l := &containerLaunch{Runtime: rt, Plan: container.ImagePlan{Image: "img:1", Kind: container.KindConfigured}, SandboxProfile: "/p.json", Agent: "codex", Binary: "codex"}
	if err := o.ensureContainerSandbox(context.Background(), l); err != nil {
		t.Fatal(err)
	}
	if len(probes) != 1 || !strings.HasSuffix(probes[0], " img:1 codex sandbox -- true") ||
		!strings.Contains(probes[0], "seccomp=/p.json") {
		t.Fatalf("probes = %q", probes)
	}
	if err := o.ensureContainerSandbox(context.Background(), l); err != nil || len(probes) != 1 {
		t.Fatalf("second check: %v, probes %d; want the cached pass", err, len(probes))
	}

	other := *l
	other.Agent, other.Binary = "claude", "claude"
	fail = true
	for i := 0; i < 2; i++ {
		err := o.ensureContainerSandbox(context.Background(), &other)
		if err == nil || !strings.Contains(err.Error(), "No permissions") {
			t.Fatalf("failing check %d = %v", i, err)
		}
	}
	if len(probes) != 3 {
		t.Fatalf("probes = %d; a failure must not be cached", len(probes))
	}
	if err := o.ensureContainerSandbox(context.Background(), &containerLaunch{Runtime: rt, Plan: container.ImagePlan{Image: "img:1", Kind: container.KindConfigured}}); err != nil || len(probes) != 3 {
		t.Fatalf("a run without a CLI sandbox was probed: %v", err)
	}
}

// Without a usable container runtime the start fails: the agent never runs
// on the host instead.
func TestStartInContainerFailsWithoutRuntime(t *testing.T) {
	stubContainerRuntime(t, container.Runtime{}, errors.New("no container runtime found"))
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, containerConfig(t, dataDir))
	fake.mu.Lock()
	fake.shell = "bash"
	fake.mu.Unlock()
	createSharedTask(t, st, "tsk_noengine", repo)

	if _, err := o.StartTask(context.Background(), "tsk_noengine"); err == nil {
		t.Fatal("StartTask succeeded")
	}
	view, err := o.GetTask(context.Background(), "tsk_noengine")
	if err != nil || view.Task.Status != model.TaskFailed || !strings.Contains(view.Task.Error, "container") {
		t.Fatalf("start = %+v, want failed with a container reason", view.Task)
	}
	if n := len(fake.workspaceEnvs()); n != 0 {
		t.Fatalf("workspace created %d times without a container runtime", n)
	}
}

// When the wrapper cannot be put first on the pane's PATH, herdr would start
// the host's agent: the start fails instead.
func TestStartInContainerFailsWithoutShell(t *testing.T) {
	eng := newFakeEngine(t)
	stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: eng.bin}, nil)
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, _ := newPhase3Test(t, containerConfig(t, dataDir))
	createSharedTask(t, st, "tsk_ctrshell", repo)

	if _, err := o.StartTask(context.Background(), "tsk_ctrshell"); err == nil {
		t.Fatal("StartTask succeeded")
	}
	view, err := o.GetTask(context.Background(), "tsk_ctrshell")
	if err != nil || view.Task.Status != model.TaskFailed {
		t.Fatalf("start = %+v, want failed", view)
	}
}

// A workspace that holds the server's data directory is never mounted.
func TestStartInContainerRefusesWorkspaceHoldingState(t *testing.T) {
	eng := newFakeEngine(t)
	stubContainerRuntime(t, container.Runtime{Name: container.Docker, Binary: eng.bin}, nil)
	repo := newGitRepo(t)
	dataDir := filepath.Join(repo, "state")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	o, st, fake := newPhase3Test(t, containerConfig(t, dataDir))
	fake.mu.Lock()
	fake.shell = "bash"
	fake.mu.Unlock()
	createSharedTask(t, st, "tsk_ctrstate", repo)

	_, err := o.StartTask(context.Background(), "tsk_ctrstate")
	if err == nil || !strings.Contains(err.Error(), "contains the server's state") {
		t.Fatalf("StartTask err = %v, want a refusal", err)
	}
	if n := len(fake.workspaceEnvs()); n != 0 {
		t.Fatalf("workspace created %d times", n)
	}
}

// The wrapper passes DELTA_AGENT_AGENT_ENV's names as --env NAME, never a
// value, and drops a list that is not plain names.
func TestContainerWrapperPassesEnvByName(t *testing.T) {
	eng := newFakeEngine(t)
	dir := t.TempDir()
	link := filepath.Join(dir, "claude-engine")
	if err := os.Symlink(eng.bin, link); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "claude")
	body := containerWrapperScript("docker", link, []string{"run", "--rm", "--env", "TERM"}, "img:1", "claude", false, nil)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(agentEnv string) string {
		cmd := exec.Command(script, "--flag", "two words")
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "DELTA_AGENT_TOKEN=s3cret-value", "FOO=bar",
			envPlatformAgentEnv + "=" + agentEnv}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("wrapper: %v: %s", err, out)
		}
		return string(out)
	}
	out := run("DELTA_AGENT_TOKEN,FOO")
	want := "run\n--rm\n--env\nTERM\n--env\nDELTA_AGENT_TOKEN\n--env\nFOO\nimg:1\nclaude\n--flag\ntwo words\n"
	if out != want {
		t.Errorf("engine argv =\n%s\nwant\n%s", out, want)
	}
	if strings.Contains(out, "s3cret") {
		t.Errorf("a value reached the engine's command line:\n%s", out)
	}
	out = run("FOO;id,BAR*,*")
	if strings.Contains(out, "FOO") || strings.Contains(out, "BAR") {
		t.Errorf("unsafe names passed through:\n%s", out)
	}
	if !strings.Contains(out, "\nimg:1\nclaude\n") {
		t.Errorf("image and agent missing:\n%s", out)
	}
}

// The wrapper runs the engine with the variables that choose it as the
// server has them, whatever the pane's environment says: a DOCKER_HOST only
// the pane has is dropped, one the server has is set, so the container runs
// on the engine the server probed. Those names never reach the container.
func TestContainerWrapperPinsEngineEnv(t *testing.T) {
	dir := t.TempDir()
	engine := filepath.Join(dir, "docker")
	if err := os.WriteFile(engine, []byte("#!/bin/sh\n"+
		"echo \"DOCKER_HOST=${DOCKER_HOST-unset}\"\n"+
		"echo \"CONTAINER_HOST=${CONTAINER_HOST-unset}\"\n"+
		"echo \"DOCKER_CONTEXT=${DOCKER_CONTEXT-unset}\"\n"+
		"printf '%s\\n' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "claude-engine")
	if err := os.Symlink(engine, link); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "claude")
	pinned := []string{"DOCKER_HOST=unix:///run/user/1000/docker.sock", "DOCKER_CONTEXT", "CONTAINER_HOST"}
	body := containerWrapperScript("docker", link, []string{"run"}, "img:1", "claude", false, pinned)
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(script)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"),
		"DOCKER_HOST=unix:///var/run/docker.sock", "DOCKER_CONTEXT=other", "FOO=bar",
		envPlatformAgentEnv + "=DOCKER_HOST,FOO,DOCKER_CONTEXT"}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("wrapper: %v: %s", err, out)
	}
	want := "DOCKER_HOST=unix:///run/user/1000/docker.sock\nCONTAINER_HOST=unset\nDOCKER_CONTEXT=unset\n" +
		"run\n--env\nFOO\nimg:1\nclaude\n"
	if string(out) != want {
		t.Errorf("engine saw\n%s\nwant\n%s", out, want)
	}
	env := container.EngineEnv()
	for _, name := range []string{"DOCKER_HOST", "CONTAINER_HOST"} {
		if !slices.ContainsFunc(env, func(e string) bool { return e == name || strings.HasPrefix(e, name+"=") }) {
			t.Errorf("EngineEnv %v does not name %s", env, name)
		}
	}
}

// The sweep removes this instance's containers whose run has ended or is
// gone, and leaves a live run's container alone.
func TestSweepContainersRemovesEndedRuns(t *testing.T) {
	eng := newFakeEngine(t)
	rt := container.Runtime{Name: container.Docker, Binary: eng.bin}
	stubContainerRuntime(t, rt, nil)
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, _ := newPhase3Test(t, containerConfig(t, dataDir))
	createSharedTask(t, st, "tsk_sweep", repo)
	now := time.Now().UTC()
	ended := now
	for _, r := range []model.Run{
		{ID: "run_live", TaskID: "tsk_sweep", Attempt: 1, AgentKind: "claude", Status: model.RunRunning, StartedAt: now},
		{ID: "run_ended", TaskID: "tsk_sweep", Attempt: 2, AgentKind: "claude", Status: model.RunEnded, StartedAt: now, EndedAt: &ended},
	} {
		if err := st.CreateRun(context.Background(), r); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(eng.dir, "ps"),
		[]byte("platform-run_live\nplatform-run_ended\nplatform-run_gone\nsomething-else\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	o.sweepContainers(context.Background())

	calls := eng.calls(t)
	wantPS := "ps -a --filter label=" + containerLabelInstance + "=" + container.Instance(dataDir) + " --format {{.Names}}"
	if len(calls) != 2 || calls[0] != wantPS || calls[1] != "rm -f platform-run_ended platform-run_gone" {
		t.Fatalf("engine calls = %q", calls)
	}
}

// OpenCode's API runs in a container like the task's, so a session it
// creates is in the container home's database.
func TestRunOpenCodeAPIInContainer(t *testing.T) {
	eng := newFakeEngine(t)
	stubContainerRuntime(t, container.Runtime{Name: container.Podman, Binary: eng.bin, Rootless: true}, nil)
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, _, _ := newPhase3Test(t, containerConfig(t, dataDir))
	var got []string
	old := containerOutput
	t.Cleanup(func() { containerOutput = old })
	containerOutput = func(_ context.Context, bin string, args ...string) ([]byte, error) {
		got = append([]string{bin}, args...)
		return []byte(`{"id":"ses_1"}`), nil
	}

	out, err := o.runOpenCodeAPI(context.Background(), repo, "session.create", "-d", "{}")
	if err != nil || string(out) != `{"id":"ses_1"}` {
		t.Fatalf("runOpenCodeAPI = %q, %v", out, err)
	}
	line := strings.Join(got, " ")
	for _, want := range []string{
		eng.bin + " run --rm --init ",
		"--userns keep-id",
		"--workdir " + repo,
		"--mount type=bind,source=" + repo + ",target=" + repo,
		container.BuiltinImage() + " opencode api session.create -d {}",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("engine argv missing %q:\n%s", want, line)
		}
	}
	if strings.Contains(line, " -t ") || strings.Contains(line, "--user ") {
		t.Errorf("one-shot podman call has a terminal or --user:\n%s", line)
	}
}

func TestContainerLimits(t *testing.T) {
	ts := config.Defaults().TaskScope
	var spec container.Spec
	containerLimits(&spec, ts)
	if spec.Memory != "6G" || spec.MemoryReservation != "4G" || spec.MemorySwap != "7516192768" {
		t.Errorf("limits = %q %q %q", spec.Memory, spec.MemoryReservation, spec.MemorySwap)
	}
	off := false
	ts.Enabled = &off
	spec = container.Spec{}
	containerLimits(&spec, ts)
	if spec.Memory != "" || spec.MemorySwap != "" {
		t.Errorf("limits with the task scope off = %+v", spec)
	}
}

// Under a rootless Docker the agent is the container's root, so its
// containers tell Claude Code it runs in a sandbox: Full auto
// (bypassPermissions) refuses to start as root otherwise. No other engine
// sets it, and every container keeps Claude Code's temporary folder.
func TestContainerEnvRootlessDocker(t *testing.T) {
	for _, tc := range []struct {
		rt   container.Runtime
		want bool
	}{
		{container.Runtime{Name: container.Docker, Rootless: true}, true},
		{container.Runtime{Name: container.Docker}, false},
		{container.Runtime{Name: container.Podman, Rootless: true}, false},
	} {
		env := containerEnv(tc.rt)
		if got := slices.Contains(env, "IS_SANDBOX=1"); got != tc.want {
			t.Errorf("%s rootless=%v: IS_SANDBOX=1 set %v, want %v", tc.rt.Name, tc.rt.Rootless, got, tc.want)
		}
		if !slices.Contains(env, "CLAUDE_CODE_TMPDIR=/var/tmp") {
			t.Errorf("%s rootless=%v: env %v lost CLAUDE_CODE_TMPDIR", tc.rt.Name, tc.rt.Rootless, env)
		}
	}
}

// Stopping a task removes its run's container at once, with Podman's
// immediate kill: closing the pane leaves a Podman container running, whose
// agent would otherwise go on until the next sweep.
func TestStopRemovesRunContainer(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	eng := newFakeEngine(t)
	stubContainerRuntime(t, container.Runtime{Name: container.Podman, Binary: eng.bin, Rootless: true}, nil)
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, containerConfig(t, dataDir))
	fake.mu.Lock()
	fake.shell = "bash"
	fake.mu.Unlock()
	if err := st.CreateTask(context.Background(), model.Task{ID: "tsk_stop", Title: "c", Prompt: "do", RepoPath: repo,
		AgentKind: "claude", Status: model.TaskQueued}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.StartTask(context.Background(), "tsk_stop"); err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	runs, err := st.ListRuns(context.Background(), "tsk_stop")
	if err != nil || len(runs) != 1 {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	view, err := o.StopTask(context.Background(), "tsk_stop")
	if err != nil || view.Task.Status != model.TaskStopped {
		t.Fatalf("StopTask = %+v, %v", view, err)
	}
	want := "rm -f --time 0 platform-" + runs[0].ID
	deadline := time.Now().Add(5 * time.Second)
	for !slices.Contains(eng.calls(t), want) {
		if time.Now().After(deadline) {
			t.Fatalf("engine calls %q lack %q", eng.calls(t), want)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
