package orchestrator

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// agentUserStub fakes the agent account, sudo, setfacl and getfacl, and the
// mounted home view. git calls run for real.
type agentUserStub struct {
	mu    sync.Mutex
	calls []string
	acl   map[string]string // getfacl output per path
}

func stubAgentUser(t *testing.T, exists bool) *agentUserStub {
	t.Helper()
	s := &agentUserStub{acl: map[string]string{}}
	oldLookup, oldLook, oldCmd, oldView := agentUserLookup, agentLookPath, agentCommand, agentHomeViewCheck
	t.Cleanup(func() {
		agentUserLookup, agentLookPath, agentCommand, agentHomeViewCheck = oldLookup, oldLook, oldCmd, oldView
	})
	agentUserLookup = func(name string) (*user.User, error) {
		if !exists {
			return nil, user.UnknownUserError(name)
		}
		return &user.User{Username: name, Uid: "4242", Gid: "4242", HomeDir: "/home/" + name}, nil
	}
	agentLookPath = func(name string) (string, error) { return "/usr/bin/" + name, nil }
	agentHomeViewCheck = func(string) error { return nil }
	agentCommand = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "git" {
			return exec.CommandContext(ctx, name, args...).CombinedOutput()
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.calls = append(s.calls, name+" "+strings.Join(args, " "))
		if name == "getfacl" {
			return []byte(s.acl[args[len(args)-1]]), nil
		}
		return nil, nil
	}
	return s
}

func (s *agentUserStub) log() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

func agentUserConfig(dataDir string) func(*config.Config) {
	return func(c *config.Config) {
		c.Storage.DataDir = dataDir
		disabled := false
		c.TaskScope.Enabled = &disabled
		c.AgentUser = config.AgentUserConfig{Name: "platform-agent", HomeView: filepath.Join(dataDir, "agent-home")}
	}
}

// With [agent_user] set the wrapper starts the agent through sudo as that
// user, even with the systemd scope off, hands the run's environment across
// by name, and the workspace is granted to the agent before it starts.
func TestStartAsAgentUser(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	stub := stubAgentUser(t, true)
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, agentUserConfig(dataDir))
	fake.mu.Lock()
	fake.shell = "bash"
	fake.mu.Unlock()
	now := model.Task{ID: "tsk_agent", Title: "a", Prompt: "do", RepoPath: repo, AgentKind: "claude",
		Status: model.TaskQueued, AgentConfigDir: "/home/me/.claude-work"}
	if err := st.CreateTask(context.Background(), now); err != nil {
		t.Fatal(err)
	}

	view, err := o.StartTask(context.Background(), "tsk_agent")
	if err != nil {
		t.Fatalf("StartTask: %v", err)
	}
	if view.Task.Status == model.TaskFailed {
		t.Fatalf("start failed: %+v", view.Task)
	}
	wantDir := filepath.Join(dataDir, "task-scope", "tsk_agent", "bin")
	body, err := os.ReadFile(filepath.Join(wantDir, "claude"))
	if err != nil {
		t.Fatalf("read wrapper: %v", err)
	}
	for _, want := range []string{
		`exec '/usr/bin/sudo' -n -u 'platform-agent' -H "--preserve-env=$platform_keep" -- /bin/sh -lc 'exec "$0" "$@"' 'claude' "$@"`,
		"platform_keep='TERM,",
	} {
		if !strings.Contains(string(body), want) {
			t.Errorf("wrapper missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(string(body), "systemd-run") {
		t.Errorf("wrapper starts a scope with the scope off:\n%s", body)
	}

	envs := fake.workspaceEnvs()
	if len(envs) != 1 {
		t.Fatalf("workspace envs = %d", len(envs))
	}
	env := envs[0]
	if _, ok := env["CLAUDE_CONFIG_DIR"]; ok {
		t.Errorf("CLAUDE_CONFIG_DIR passed to a separate agent user: %q", env["CLAUDE_CONFIG_DIR"])
	}
	keep := strings.Split(env[envPlatformAgentEnv], ",")
	for _, want := range []string{envPlatformToken, envPlatformURL, envPlatformTask} {
		if !containsString(keep, want) {
			t.Errorf("%s = %q, missing %s", envPlatformAgentEnv, env[envPlatformAgentEnv], want)
		}
	}
	if containsString(keep, "PATH") {
		t.Errorf("%s carries PATH", envPlatformAgentEnv)
	}
	if _, ok := env[envPlatformTaskScope]; ok {
		t.Errorf("%s set without a scope", envPlatformTaskScope)
	}

	granted := false
	for _, c := range stub.log() {
		if strings.HasPrefix(c, "setfacl -R -m u:platform-agent:rwX,d:u:platform-agent:rwX,d:u:") && strings.HasSuffix(c, " "+repo) {
			granted = true
		}
	}
	if !granted {
		t.Errorf("workspace not granted; calls = %q", stub.log())
	}
	calls := fake.paneCallLog()
	if len(calls) == 0 || calls[len(calls)-1] != "agent.start" {
		t.Fatalf("pane calls = %q", calls)
	}
}

// A configured agent user that does not exist fails the start: the agent
// never runs as the operator instead.
func TestStartAsMissingAgentUserFails(t *testing.T) {
	stubAgentUser(t, false)
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, fake := newPhase3Test(t, agentUserConfig(dataDir))
	fake.mu.Lock()
	fake.shell = "bash"
	fake.mu.Unlock()
	createSharedTask(t, st, "tsk_nouser", repo)

	if _, err := o.StartTask(context.Background(), "tsk_nouser"); err == nil {
		t.Fatal("StartTask succeeded")
	}
	view, err := o.GetTask(context.Background(), "tsk_nouser")
	if err != nil || view.Task.Status != model.TaskFailed {
		t.Fatalf("start = %+v, want failed", view)
	}
	if n := len(fake.workspaceEnvs()); n != 0 {
		t.Fatalf("workspace created %d times for an unusable agent user", n)
	}
}

// A workspace that contains the server's data directory is refused before
// any grant: setfacl -R on it would hand the agent user delta-agent.db and the
// secrets key.
func TestStartAsAgentUserRefusesWorkspaceHoldingState(t *testing.T) {
	stub := stubAgentUser(t, true)
	repo := newGitRepo(t)
	dataDir := filepath.Join(repo, "state")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	o, st, fake := newPhase3Test(t, agentUserConfig(dataDir))
	fake.mu.Lock()
	fake.shell = "bash"
	fake.mu.Unlock()
	createSharedTask(t, st, "tsk_state", repo)

	_, err := o.StartTask(context.Background(), "tsk_state")
	if err == nil || !strings.Contains(err.Error(), "contains the server's state") {
		t.Fatalf("StartTask err = %v, want a refusal", err)
	}
	for _, c := range stub.log() {
		if strings.HasPrefix(c, "setfacl") {
			t.Fatalf("granted despite the refusal: %q", stub.log())
		}
	}
	if n := len(fake.workspaceEnvs()); n != 0 {
		t.Fatalf("workspace created %d times", n)
	}
}

func TestRefuseStateGrant(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "data")
	db := filepath.Join(root, "elsewhere", "delta-agent.db")
	o, _, _ := newPhase3Test(t, func(c *config.Config) {
		c.Storage.DataDir = data
		c.Server.DB = db
	})
	for _, tc := range []struct {
		tree string
		ok   bool
	}{
		{filepath.Join(data, "worktrees", "tsk_1"), true},
		{filepath.Join(root, "repo"), true},
		{data, false},
		{root, false},
		{filepath.Join(root, "elsewhere"), false},
	} {
		err := o.refuseStateExposure("agent user platform-agent", []string{tc.tree})
		if (err == nil) != tc.ok {
			t.Errorf("refuseStateExposure(%s) = %v, want ok=%v", tc.tree, err, tc.ok)
		}
	}
}

// When the pane's shell cannot be named the wrapper might not be first on
// PATH; with an agent user that would run the operator's binary as the
// operator, so the start fails instead.
func TestStartAsAgentUserFailsWithoutShell(t *testing.T) {
	stubAgentUser(t, true)
	dataDir := t.TempDir()
	repo := newGitRepo(t)
	o, st, _ := newPhase3Test(t, agentUserConfig(dataDir))
	createSharedTask(t, st, "tsk_noshell", repo)

	if _, err := o.StartTask(context.Background(), "tsk_noshell"); err == nil {
		t.Fatal("StartTask succeeded")
	}
	view, err := o.GetTask(context.Background(), "tsk_noshell")
	if err != nil || view.Task.Status != model.TaskFailed {
		t.Fatalf("start = %+v, want failed", view)
	}
}

// The wrapper's keep list takes DELTA_AGENT_AGENT_ENV and the pane's HERDR_*
// names, and ignores a list that is not plain names.
func TestAgentWrapperKeepList(t *testing.T) {
	dir := t.TempDir()
	sudo := filepath.Join(dir, "sudo")
	if err := os.WriteFile(sudo, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	id := &agentIdentity{Name: "platform-agent", Sudo: sudo}
	script := filepath.Join(dir, "claude")
	body := taskWrapperScript(config.Defaults().TaskScope, "", "", "", agentKeepPrelude(), agentLaunchSnippet(id, "claude"), "", systemdRunSupport{})
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(agentEnv string) string {
		cmd := exec.Command(script, "--flag")
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HERDR_PANE_ID=p1", envPlatformAgentEnv + "=" + agentEnv}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("wrapper: %v: %s", err, out)
		}
		return string(out)
	}
	out := run("DELTA_AGENT_TOKEN,FOO")
	for _, want := range []string{"-n\n-u\nplatform-agent\n-H\n", ",DELTA_AGENT_TOKEN,FOO,HERDR_PANE_ID\n", "\nclaude\n--flag\n"} {
		if !strings.Contains(out, want) {
			t.Errorf("sudo argv missing %q:\n%s", want, out)
		}
	}
	if out := run("FOO;id"); strings.Contains(out, "FOO") {
		t.Errorf("unsafe keep list passed through:\n%s", out)
	}
}

func TestAgentEnvList(t *testing.T) {
	got := agentEnvList(map[string]string{
		"PATH": "x", "DELTA_AGENT_TOKEN": "t", "CLAUDE_CONFIG_DIR": "d", "B_VAR": "1", "bad-name": "2",
		envPlatformAgentEnv: "old",
	})
	if got != "B_VAR,DELTA_AGENT_TOKEN" {
		t.Fatalf("agentEnvList = %q", got)
	}
}

func TestParseACL(t *testing.T) {
	acl := parseACL("user::rwx\nuser:platform-agent:rwx\t#effective:r-x\ngroup::r-x\nmask::r-x\nother::---\n" +
		"default:user:platform-agent:rwx\n")
	if e := acl["user:platform-agent"]; e.perms != "rwx" || e.effective() != "r-x" {
		t.Errorf("user entry = %+v", e)
	}
	if e := acl["default:user:platform-agent"]; e.effective() != "rwx" {
		t.Errorf("default entry = %+v", e)
	}
	if e := acl["other:"]; e.perms != "---" {
		t.Errorf("other entry = %+v", e)
	}
}

// A traverse grant adds --x where the agent has no entry, re-enables an
// entry a chmod masked, and leaves a wider working entry alone.
func TestGrantAgentTraverse(t *testing.T) {
	stub := stubAgentUser(t, true)
	root := t.TempDir()
	a := filepath.Join(root, "a")
	b := filepath.Join(a, "b")
	if err := os.MkdirAll(b, 0o700); err != nil {
		t.Fatal(err)
	}
	stub.acl[b] = "user:platform-agent:rwx\n"
	stub.acl[a] = "user:platform-agent:r--\t#effective:---\n"
	id := &agentIdentity{Name: "platform-agent", GID: 4242}
	if err := grantAgentTraverse(context.Background(), id, b); err != nil {
		t.Fatal(err)
	}
	var sets []string
	for _, c := range stub.log() {
		if strings.HasPrefix(c, "setfacl") {
			sets = append(sets, c)
		}
	}
	if len(sets) < 2 || sets[0] != "setfacl -m u:platform-agent:r-x "+a || sets[1] != "setfacl -m u:platform-agent:--x "+root {
		t.Fatalf("setfacl calls = %q", sets)
	}
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
