package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/instancelock"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

// fakeUninstallManager is a service manager whose files tests write themselves.
type fakeUninstallManager struct {
	dir           string
	usableErr     error
	unregisterErr error
	calls         []string
	state         serviceState
	// onUnregister runs when a service is stopped.
	onUnregister func()
}

func (m *fakeUninstallManager) Kind() string            { return "systemd" }
func (m *fakeUninstallManager) Unit(name string) string { return name + ".service" }
func (m *fakeUninstallManager) Dir() string             { return m.dir }
func (m *fakeUninstallManager) File(name string) string {
	return filepath.Join(m.dir, name+".service")
}
func (m *fakeUninstallManager) NameOf(file string) string {
	name, ok := strings.CutSuffix(filepath.Base(file), ".service")
	if !ok || strings.Contains(name, "@") {
		return ""
	}
	return name
}
func (m *fakeUninstallManager) Usable(context.Context) error { return m.usableErr }
func (m *fakeUninstallManager) AppendsLog(context.Context) bool {
	return false
}
func (m *fakeUninstallManager) Render(d serviceDef) []byte { return renderSystemdUnit(d) }
func (m *fakeUninstallManager) Parse(data []byte) (serviceDef, bool) {
	return parseSystemdUnit(data)
}
func (m *fakeUninstallManager) Register(context.Context, string) error { return nil }
func (m *fakeUninstallManager) Start(context.Context, string) error    { return nil }
func (m *fakeUninstallManager) Stop(context.Context, string) error     { return nil }
func (m *fakeUninstallManager) Restart(context.Context, string) error  { return nil }
func (m *fakeUninstallManager) Unregister(_ context.Context, name string) error {
	m.calls = append(m.calls, "unregister:"+name)
	if m.onUnregister != nil {
		m.onUnregister()
	}
	return m.unregisterErr
}
func (m *fakeUninstallManager) Forget(_ context.Context, name string) {
	m.calls = append(m.calls, "forget:"+name)
}
func (m *fakeUninstallManager) State(context.Context, string) (serviceState, error) {
	return m.state, nil
}
func (m *fakeUninstallManager) JournalCommand(string, int, bool) []string { return nil }

// uninstallWorld is one isolated machine for an uninstall CLI test.
type uninstallWorld struct {
	t       *testing.T
	root    string
	home    string
	cfg     config.Config
	cfgPath string
	dataDir string
	out     bytes.Buffer
	errOut  bytes.Buffer

	mgr  *fakeUninstallManager
	goos string

	scopes           []string
	sliceOf          map[string]string
	listErr          error
	listFailAfter    int
	listCalls        int
	stopErr          map[string]error
	stopRemovesOnErr map[string]bool
	showErr          map[string]error
	systemctlCalls   []string

	serverPIDValue int
	// serverLocked holds the database without a known pid.
	serverLocked bool
	// onTerminate runs on every terminate, before the host dies.
	onTerminate func(pid int)

	hostPIDValue        int
	hostSockets         []string
	hostDiesOnTerminate bool
	terminateErr        error
	terminated          []int
	clock               time.Time
	sleepCalls          int

	confirm      func(string) (bool, error)
	confirmCalls []string

	mounts map[string]bool
	// onStopScope overrides what systemctl stop does to the scope list;
	// nil removes the scope.
	onStopScope func(unit string)

	loadConfigOverride func(context.Context, string) (config.Config, error)
	openStoreOverride  func(context.Context, string) (*store.Store, error)

	planWorktreesFn  func(ctx context.Context, paths, taskIDs []string, root string) (*worktree.UninstallPlan, error)
	applyWorktreesFn func(context.Context, *worktree.UninstallPlan) error
	planCalls        int
	applyCalls       int
	planPaths        []string
	appliedPlan      *worktree.UninstallPlan

	stripErr   error
	stripCalls int
	stripPaths [][]string
}

// newUninstallWorld keeps the root short: a direct-backend host socket path
// must stay under the kernel's 107-byte limit.
func newUninstallWorld(t *testing.T) *uninstallWorld {
	t.Helper()
	root, err := os.MkdirTemp("", "pu-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	home := filepath.Join(root, "h")
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "c"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "d"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "k"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(root, "r"))
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	cfg, err := config.LoadReadOnly(filepath.Join(root, "no-such-template.toml"))
	if err != nil {
		t.Fatalf("LoadReadOnly: %v", err)
	}
	// A new install defaults to the built-in terminal host.
	cfg.Runtime.Backend = config.BackendHerdr
	cfgPath, err := config.DefaultPath()
	if err != nil {
		t.Fatalf("DefaultPath: %v", err)
	}
	return &uninstallWorld{
		t:       t,
		root:    root,
		home:    home,
		cfg:     cfg,
		cfgPath: cfgPath,
		dataDir: cfg.Storage.DataDir,
		mgr: &fakeUninstallManager{
			dir: filepath.Join(root, "c", "systemd", "user"),
		},
		goos:             "linux",
		sliceOf:          map[string]string{},
		stopErr:          map[string]error{},
		stopRemovesOnErr: map[string]bool{},
		showErr:          map[string]error{},
		mounts:           map[string]bool{},
		clock:            time.Unix(1_700_000_000, 0),
	}
}

func (w *uninstallWorld) cli() uninstallCLI {
	c := uninstallCLI{
		out:    &w.out,
		errOut: &w.errOut,
		getenv: os.Getenv,
		goos:   w.goos,
		configPath: func() (string, error) {
			return w.cfgPath, nil
		},
		loadConfig: func(ctx context.Context, path string) (config.Config, error) {
			if w.loadConfigOverride != nil {
				return w.loadConfigOverride(ctx, path)
			}
			return w.cfg, nil
		},
		mgr:       w.mgr,
		systemctl: w.systemctl,
		hostPID: func(socket string) int {
			w.hostSockets = append(w.hostSockets, socket)
			if socket != w.cfg.Runtime.HostSocket {
				return 0
			}
			return w.hostPIDValue
		},
		serverPID: func(context.Context, config.Config) int { return w.serverPIDValue },
		dbLocked:  func(config.Config) bool { return w.serverLocked || w.serverPIDValue > 0 },
		terminate: func(pid int) error {
			w.terminated = append(w.terminated, pid)
			if w.onTerminate != nil {
				w.onTerminate(pid)
			}
			if w.hostDiesOnTerminate {
				w.hostPIDValue = 0
			}
			return w.terminateErr
		},
		sleep: func(d time.Duration) {
			w.sleepCalls++
			w.clock = w.clock.Add(d)
		},
		now:     func() time.Time { return w.clock },
		isMount: func(path string) bool { return w.mounts[absClean(path)] },
		stripAgentAccess: func(_ context.Context, _ config.Config, paths []string) error {
			w.stripCalls++
			w.stripPaths = append(w.stripPaths, append([]string(nil), paths...))
			return w.stripErr
		},
	}
	if w.confirm != nil {
		c.confirm = func(prompt string) (bool, error) {
			w.confirmCalls = append(w.confirmCalls, prompt)
			return w.confirm(prompt)
		}
	}
	if w.openStoreOverride != nil {
		c.openStore = w.openStoreOverride
	}
	c.planWorktrees = func(ctx context.Context, paths, taskIDs []string, root string) (*worktree.UninstallPlan, error) {
		w.planCalls++
		w.planPaths = append([]string(nil), paths...)
		if w.planWorktreesFn != nil {
			return w.planWorktreesFn(ctx, paths, taskIDs, root)
		}
		return worktree.PlanUninstall(ctx, paths, taskIDs, root)
	}
	c.applyWorktrees = func(ctx context.Context, plan *worktree.UninstallPlan) error {
		w.applyCalls++
		w.appliedPlan = plan
		if w.applyWorktreesFn != nil {
			return w.applyWorktreesFn(ctx, plan)
		}
		return worktree.ApplyUninstall(ctx, plan)
	}
	return c
}

func (w *uninstallWorld) run(args ...string) int {
	w.out.Reset()
	w.errOut.Reset()
	return w.cli().run(context.Background(), args)
}

func (w *uninstallWorld) systemctl(_ context.Context, args ...string) (string, error) {
	w.systemctlCalls = append(w.systemctlCalls, strings.Join(args, " "))
	if len(args) == 0 {
		return "", nil
	}
	switch args[0] {
	case "list-units":
		w.listCalls++
		if w.listErr != nil && (w.listFailAfter == 0 || w.listCalls > w.listFailAfter) {
			return "", w.listErr
		}
		var b strings.Builder
		for _, unit := range w.scopes {
			fmt.Fprintf(&b, "%s loaded active running test scope\n", unit)
		}
		return b.String(), nil
	case "show":
		unit := args[len(args)-1]
		if err := w.showErr[unit]; err != nil {
			return "", err
		}
		return w.sliceOf[unit] + "\n", nil
	case "stop":
		unit := args[len(args)-1]
		if err := w.stopErr[unit]; err != nil {
			if w.stopRemovesOnErr[unit] {
				w.removeScope(unit)
			}
			return "", err
		}
		if strings.HasSuffix(unit, ".scope") {
			if w.onStopScope != nil {
				w.onStopScope(unit)
			} else {
				w.removeScope(unit)
			}
		}
		return "", nil
	default:
		return "", nil
	}
}

func (w *uninstallWorld) removeScope(unit string) {
	out := w.scopes[:0]
	for _, u := range w.scopes {
		if u != unit {
			out = append(out, u)
		}
	}
	w.scopes = out
}

func (w *uninstallWorld) writeFile(path, content string) {
	w.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		w.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		w.t.Fatal(err)
	}
}

func (w *uninstallWorld) writeConfigFile() string {
	w.t.Helper()
	w.writeFile(w.cfgPath, "# test config\n")
	return w.cfgPath
}

func (w *uninstallWorld) writeServiceFile(name string, platform bool) string {
	w.t.Helper()
	body := "# Someone else's service\n[Service]\nExecStart=/bin/true\n"
	if platform {
		body = "# Delta Agent's login service, " + serviceMarker + ".\n" +
			"[Service]\nExecStart=/bin/true\n"
	}
	path := w.mgr.File(name)
	w.writeFile(path, body)
	return path
}

func (w *uninstallWorld) seedDB(fn func(context.Context, *store.Store)) {
	w.t.Helper()
	if err := os.MkdirAll(filepath.Dir(w.cfg.Server.DB), 0o700); err != nil {
		w.t.Fatal(err)
	}
	st, err := store.Open(w.cfg.Server.DB)
	if err != nil {
		w.t.Fatalf("open store: %v", err)
	}
	defer st.Close()
	fn(context.Background(), st)
}

func (w *uninstallWorld) seedProject(ctx context.Context, st *store.Store, name, path string) *model.Project {
	w.t.Helper()
	p, err := st.CreateProject(ctx, model.Project{Name: name, Path: path})
	if err != nil {
		w.t.Fatalf("CreateProject: %v", err)
	}
	return p
}

func seedCheckRun(t *testing.T, st *store.Store, taskID, projectID, checkRunID string) {
	t.Helper()
	ctx := context.Background()
	task := model.Task{
		ID: taskID, Title: "Check task", Prompt: "p", RepoPath: "/tmp/project",
		AgentKind: "claude", Status: model.TaskDone,
	}
	if projectID != "" {
		task.ProjectID = projectID
	}
	if err := st.CreateTask(ctx, task); err != nil {
		t.Fatalf("CreateTask %s: %v", taskID, err)
	}
	chk, err := st.CreateCheck(ctx, model.Check{
		ProjectID: projectID, Name: "Unit", Command: "true", Enabled: true,
	})
	if err != nil {
		t.Fatalf("CreateCheck: %v", err)
	}
	if _, err := st.QueueCheckRuns(ctx, []model.CheckRun{{
		ID: checkRunID, TaskID: taskID, CheckID: chk.ID, Name: "Unit", Command: "true",
	}}); err != nil {
		t.Fatalf("QueueCheckRuns: %v", err)
	}
}

func requireExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Errorf("%s does not exist: %v", path, err)
	}
}

func requireGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s still exists (err %v)", path, err)
	}
}

func uninstallRunGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

func makeUninstallRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	uninstallRunGit(t, dir, "init", "-b", "main")
	uninstallRunGit(t, dir, "config", "user.email", "test@example.com")
	uninstallRunGit(t, dir, "config", "user.name", "Delta Agent Test")
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	uninstallRunGit(t, dir, "add", ".")
	uninstallRunGit(t, dir, "commit", "-m", "init")
	return dir
}

func systemctlCallIndex(calls []string, want string) int {
	for i, call := range calls {
		if call == want {
			return i
		}
	}
	return -1
}

func TestUninstallFullRemoval(t *testing.T) {
	w := newUninstallWorld(t)
	w.cfgPath = w.writeConfigFile()
	w.cfg.AgentUser = config.AgentUserConfig{
		Name: "delta-agent-runner", HomeView: filepath.Join(w.dataDir, "agent-home"),
	}
	w.cfg.Server.TLS = config.TLSACME
	w.cfg.Server.ACMEDir = filepath.Join(w.root, "acme-custom")

	repo := makeUninstallRepo(t)
	artifactsDir := filepath.Join(repo, artifacts.WorkDir)
	w.writeFile(filepath.Join(artifactsDir, "design.md"), "artifact\n")

	w.seedDB(func(ctx context.Context, st *store.Store) {
		prj := w.seedProject(ctx, st, "Atlas", repo)
		for _, task := range []model.Task{
			{ID: "tsk_queued", ProjectID: prj.ID, Title: "Queued", Prompt: "p",
				RepoPath: repo, AgentKind: "claude", Status: model.TaskQueued},
			{ID: "tsk_review", ProjectID: prj.ID, Title: "Review", Prompt: "p",
				RepoPath: repo, AgentKind: "claude", Status: model.TaskReview},
		} {
			if err := st.CreateTask(ctx, task); err != nil {
				t.Fatalf("CreateTask %s: %v", task.ID, err)
			}
		}
		seedCheckRun(t, st, "tsk_check", prj.ID, "ckr_1")
	})

	wtPath := filepath.Join(w.cfg.Git.WorktreeRoot, "tsk_work")
	if err := os.MkdirAll(w.cfg.Git.WorktreeRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	uninstallRunGit(t, repo, "worktree", "add", "-b", "work-skwork", wtPath, "main")
	uninstallRunGit(t, repo, "branch", "review-the-cart-review")
	uninstallRunGit(t, repo, "branch", "feature-login")

	w.writeFile(filepath.Join(w.dataDir, "backups", "daily.db"), "backup\n")
	keyPath, err := orchestrator.SecretsKeyPath(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	w.writeFile(keyPath, "key\n")
	w.writeFile(filepath.Join(w.cfg.Container.Home, "home.txt"), "container\n")
	w.writeFile(filepath.Join(w.cfg.Server.ACMEDir, "cert.pem"), "cert\n")
	for _, name := range []string{"server.log", "host.log"} {
		w.writeFile(filepath.Join(w.dataDir, name), "runtime\n")
	}
	for _, name := range []string{"sign-in", "runner-staging"} {
		w.writeFile(filepath.Join(w.dataDir, name, "file"), "runtime\n")
	}
	for _, p := range []string{
		w.cfg.Pricing.CachePath,
		w.cfg.Runtime.HostSocket,
		w.cfg.Runtime.HostSocket + ".lock",
		w.cfg.Runtime.HostSocket + ".server.lock",
	} {
		w.writeFile(p, "runtime\n")
	}
	logPath, err := herdr.SessionLogPath(w.cfg.Herdr.Session)
	if err != nil {
		t.Fatal(err)
	}
	lockPath, err := instancelock.HerdrSessionLockPath(w.cfg.Herdr.Remote, w.cfg.Herdr.Session)
	if err != nil {
		t.Fatal(err)
	}
	w.writeFile(logPath, "herdr log\n")
	w.writeFile(lockPath, "herdr lock\n")

	ownedTask := "delta-agent-task-tsk_fake-run_1.scope"
	taskMark := filepath.Join(w.dataDir, "task-scope", "tsk_fake", ownedTask)
	w.writeFile(taskMark, taskMark+"\n")
	ownedCheck := "delta-agent-check-tsk_check-ckr_1.scope"
	otherTask := "delta-agent-task-tsk_other-run_2.scope"
	wrongCheck := "delta-agent-check-tsk_other-ckr_1.scope"
	w.scopes = []string{otherTask, ownedTask, ownedCheck, wrongCheck, "random.scope"}
	w.sliceOf[ownedTask] = "deltaagent-tasks.slice"
	w.sliceOf[ownedCheck] = "deltaagent-tasks.slice"
	for _, unit := range []string{otherTask, wrongCheck, "random.scope"} {
		w.sliceOf[unit] = "other.slice"
	}

	platformSvc := w.writeServiceFile("platform", true)
	extraSvc := w.writeServiceFile("extra", true)
	foreignSvc := w.writeServiceFile("foreign", false)
	notes := filepath.Join(w.mgr.dir, "notes.txt")
	w.writeFile(notes, "notes\n")
	w.hostPIDValue = 4242
	w.hostDiesOnTerminate = true

	if code := w.run("--yes"); code != 0 {
		t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
	}
	out := w.out.String()
	for _, want := range []string{
		"Delta Agent uninstall will remove:",
		"Delta Agent uninstalled.",
		"herdr session stop delta-agent",
		"herdr session delete delta-agent",
		"delta-agent agent-user remove --agent ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if w.errOut.Len() != 0 {
		t.Errorf("stderr: %s", w.errOut.String())
	}

	for _, path := range []string{
		filepath.Dir(w.cfgPath), w.dataDir, w.cfg.Server.ACMEDir,
		artifactsDir, wtPath, platformSvc, extraSvc, logPath, lockPath,
	} {
		requireGone(t, path)
	}
	for _, path := range []string{foreignSvc, notes} {
		requireExists(t, path)
	}

	wantManagerCalls := "unregister:extra,forget:extra,unregister:platform,forget:platform"
	if got := strings.Join(w.mgr.calls, ","); got != wantManagerCalls {
		t.Errorf("manager calls = %q, want %q", got, wantManagerCalls)
	}
	if len(w.terminated) != 1 || w.terminated[0] != 4242 {
		t.Errorf("terminated = %v, want [4242]", w.terminated)
	}
	if len(w.hostSockets) == 0 {
		t.Error("terminal host PID was never queried")
	}
	for _, socket := range w.hostSockets {
		if socket != w.cfg.Runtime.HostSocket {
			t.Errorf("host PID queried for socket %q, want %q", socket, w.cfg.Runtime.HostSocket)
		}
	}

	calls := w.systemctlCalls
	for _, want := range []string{
		"stop " + ownedTask,
		"stop " + ownedCheck,
		"show --property=Slice --value -- " + otherTask,
		"show --property=Slice --value -- random.scope",
		"stop deltaagent-tasks.slice",
		"stop deltaagent.slice",
	} {
		if systemctlCallIndex(calls, want) < 0 {
			t.Errorf("systemctl calls missing %q:\n%s", want, strings.Join(calls, "\n"))
		}
	}
	for _, notWant := range []string{
		"stop " + otherTask, "stop " + wrongCheck, "stop random.scope",
	} {
		if systemctlCallIndex(calls, notWant) >= 0 {
			t.Errorf("systemctl calls unexpectedly include %q:\n%s", notWant, strings.Join(calls, "\n"))
		}
	}
	stopTaskAt := systemctlCallIndex(calls, "stop "+ownedTask)
	stopCheckAt := systemctlCallIndex(calls, "stop "+ownedCheck)
	stopTasksSliceAt := systemctlCallIndex(calls, "stop deltaagent-tasks.slice")
	stopSliceAt := systemctlCallIndex(calls, "stop deltaagent.slice")
	if !(stopTaskAt >= 0 && stopTaskAt < stopTasksSliceAt && stopTasksSliceAt < stopSliceAt) {
		t.Errorf("systemd call order wrong:\n%s", strings.Join(calls, "\n"))
	}
	if stopCheckAt < 0 || stopCheckAt > stopTasksSliceAt {
		t.Errorf("check scope stop order wrong:\n%s", strings.Join(calls, "\n"))
	}

	if w.stripCalls != 1 {
		t.Fatalf("stripAgentAccess calls = %d, want 1", w.stripCalls)
	}
	for _, want := range []string{absClean(repo), absClean(wtPath)} {
		found := false
		for _, p := range w.stripPaths[0] {
			if p == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("strip paths %v missing %q", w.stripPaths[0], want)
		}
	}

	if branches := strings.Fields(uninstallRunGit(t, repo, "for-each-ref", "--format=%(refname:short)", "refs/heads/")); strings.Join(branches, " ") != "feature-login main" {
		t.Errorf("branches = %v, want only the user's feature-login and main", branches)
	}
	worktrees := uninstallRunGit(t, repo, "worktree", "list", "--porcelain")
	if got := strings.Count(worktrees, "worktree "); got != 1 {
		t.Errorf("registered worktrees = %d, want only main:\n%s", got, worktrees)
	}

	// A second run has nothing left to do and needs no confirmation.
	if code := w.run("--yes"); code != 0 {
		t.Fatalf("second uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
	}
	if !strings.Contains(w.out.String(), "Nothing to uninstall.") {
		t.Errorf("second run output:\n%s", w.out.String())
	}
	if w.confirmCalls != nil {
		t.Errorf("unexpected confirmation on second run: %v", w.confirmCalls)
	}
}

func TestUninstallKeepData(t *testing.T) {
	w := newUninstallWorld(t)
	w.cfgPath = w.writeConfigFile()
	w.cfg.AgentUser = config.AgentUserConfig{
		Name: "delta-agent-runner", HomeView: filepath.Join(w.dataDir, "agent-home"),
	}
	w.cfg.Server.TLS = config.TLSACME
	w.cfg.Server.ACMEDir = filepath.Join(w.dataDir, "acme")

	repo := makeUninstallRepo(t)
	artifactsDir := filepath.Join(repo, artifacts.WorkDir)
	w.writeFile(filepath.Join(artifactsDir, "design.md"), "artifact\n")

	w.seedDB(func(ctx context.Context, st *store.Store) {
		prj := w.seedProject(ctx, st, "Atlas", repo)
		if err := st.CreateTask(ctx, model.Task{
			ID: "tsk_done", ProjectID: prj.ID, Title: "Done", Prompt: "p",
			RepoPath: repo, AgentKind: "claude", Status: model.TaskDone,
		}); err != nil {
			t.Fatal(err)
		}
	})

	wtPath := filepath.Join(w.cfg.Git.WorktreeRoot, "tsk_work")
	if err := os.MkdirAll(w.cfg.Git.WorktreeRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	uninstallRunGit(t, repo, "worktree", "add", "-b", "work-skwork", wtPath, "main")
	uninstallRunGit(t, repo, "branch", "orphan-abc234")

	kept := []string{
		filepath.Join(w.dataDir, "backups", "daily.db"),
		filepath.Join(w.cfg.Container.Home, "home.txt"),
		filepath.Join(w.cfg.Server.ACMEDir, "cert.pem"),
		filepath.Join(w.dataDir, "task-scope", "tsk_x", "mark"),
		filepath.Join(w.dataDir, "agent-home", "readme.txt"),
		filepath.Join(w.dataDir, "tool-calls", "entry.json"),
		filepath.Join(w.dataDir, "samples", "sample.txt"),
		filepath.Join(w.dataDir, "move", "plan.json"),
	}
	requireExists(t, w.cfg.Server.DB)
	requireExists(t, wtPath)
	for _, p := range kept {
		w.writeFile(p, "keep\n")
	}
	w.writeFile(filepath.Join(wtPath, "kept.txt"), "keep\n")
	keyPath, err := orchestrator.SecretsKeyPath(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	kept = append(kept, keyPath)
	w.writeFile(keyPath, "key\n")

	removed := []string{
		filepath.Join(w.dataDir, "server.log"),
		filepath.Join(w.dataDir, "host.log"),
		w.cfg.Pricing.CachePath,
		w.cfg.Runtime.HostSocket,
		w.cfg.Runtime.HostSocket + ".lock",
		w.cfg.Runtime.HostSocket + ".server.lock",
	}
	logPath, err := herdr.SessionLogPath(w.cfg.Herdr.Session)
	if err != nil {
		t.Fatal(err)
	}
	lockPath, err := instancelock.HerdrSessionLockPath(w.cfg.Herdr.Remote, w.cfg.Herdr.Session)
	if err != nil {
		t.Fatal(err)
	}
	removed = append(removed, logPath, lockPath,
		filepath.Join(w.dataDir, "sign-in", "token"),
		filepath.Join(w.dataDir, "runner-staging", "blob"),
	)
	for _, p := range removed {
		w.writeFile(p, "runtime\n")
	}
	svc := w.writeServiceFile("platform", true)
	w.goos = "darwin"
	w.hostPIDValue = 555
	w.hostDiesOnTerminate = true

	if code := w.run("--keep-data", "--yes"); code != 0 {
		t.Fatalf("uninstall --keep-data = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
	}
	out := w.out.String()
	for _, want := range []string{
		"Delta Agent uninstalled.",
		"Kept data in " + w.dataDir,
		"herdr session stop delta-agent",
		"delta-agent agent-user remove --agent ",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if w.errOut.Len() != 0 {
		t.Errorf("stderr: %s", w.errOut.String())
	}
	for _, p := range kept {
		requireExists(t, p)
	}
	requireExists(t, w.cfg.Server.DB)
	requireExists(t, wtPath)
	requireExists(t, filepath.Join(wtPath, "kept.txt"))
	for _, p := range removed {
		requireGone(t, p)
	}
	requireGone(t, filepath.Dir(w.cfgPath))
	requireGone(t, svc)
	requireGone(t, artifactsDir)
	if w.planCalls != 0 || w.applyCalls != 0 {
		t.Errorf("worktree plan/apply calls = %d/%d, want 0/0 with --keep-data", w.planCalls, w.applyCalls)
	}
	if w.stripCalls != 0 {
		t.Errorf("stripAgentAccess calls = %d, want 0 with --keep-data", w.stripCalls)
	}
	if len(w.terminated) != 1 || w.terminated[0] != 555 {
		t.Errorf("terminated = %v, want [555]", w.terminated)
	}
	if got := strings.Join(w.mgr.calls, ","); got != "unregister:platform,forget:platform" {
		t.Errorf("manager calls = %q", got)
	}
	if branches := uninstallRunGit(t, repo, "for-each-ref", "--format=%(refname:short)", "refs/heads/"); !strings.Contains(branches, "work-skwork") || !strings.Contains(branches, "orphan-abc234") {
		t.Errorf("branches = %q, want the task branches kept", branches)
	}
	if got := strings.Count(uninstallRunGit(t, repo, "worktree", "list", "--porcelain"), "worktree "); got != 2 {
		t.Errorf("registered worktrees = %d, want main and kept worktree", got)
	}
}

func TestUninstallLiveTasksRefused(t *testing.T) {
	w := newUninstallWorld(t)
	w.cfgPath = w.writeConfigFile()
	w.goos = "darwin"
	w.seedDB(func(ctx context.Context, st *store.Store) {
		prj := w.seedProject(ctx, st, "Atlas", t.TempDir())
		for _, task := range []model.Task{
			{ID: "tsk_start", ProjectID: prj.ID, Title: "Starting", Prompt: "p", RepoPath: prj.Path, AgentKind: "claude", Status: model.TaskStarting},
			{ID: "tsk_run", ProjectID: prj.ID, Title: "Running", Prompt: "p", RepoPath: prj.Path, AgentKind: "claude", Status: model.TaskRunning},
			{ID: "tsk_input", ProjectID: prj.ID, Title: "Waiting input", Prompt: "p", RepoPath: prj.Path, AgentKind: "claude", Status: model.TaskNeedsInput},
			{ID: "tsk_wait", ProjectID: prj.ID, Title: "Waiting", Prompt: "p", RepoPath: prj.Path, AgentKind: "claude", Status: model.TaskWaiting},
			{ID: "tsk_review", ProjectID: prj.ID, Title: "Review", Prompt: "p", RepoPath: prj.Path, AgentKind: "claude", Status: model.TaskReview},
		} {
			if err := st.CreateTask(ctx, task); err != nil {
				t.Fatalf("CreateTask %s: %v", task.ID, err)
			}
		}
	})
	svc := w.writeServiceFile("platform", true)
	w.hostPIDValue = 999
	w.hostDiesOnTerminate = true

	if code := w.run("--yes"); code != 1 {
		t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
	}
	errOut := w.errOut.String()
	if !strings.Contains(errOut, "4 tasks live; stop or settle them first") {
		t.Errorf("stderr missing live count:\n%s", errOut)
	}
	for _, id := range []string{"tsk_start", "tsk_run", "tsk_input", "tsk_wait"} {
		if !strings.Contains(errOut, id) {
			t.Errorf("stderr missing live task %s:\n%s", id, errOut)
		}
	}
	if strings.Contains(errOut, "tsk_review") {
		t.Errorf("stderr lists non-blocking review task:\n%s", errOut)
	}
	requireExists(t, w.cfgPath)
	requireExists(t, w.dataDir)
	requireExists(t, svc)
	if len(w.mgr.calls) != 0 || len(w.terminated) != 0 || len(w.systemctlCalls) != 0 {
		t.Errorf("live refusal acted: mgr=%v terminated=%v systemctl=%v", w.mgr.calls, w.terminated, w.systemctlCalls)
	}
	if w.planCalls != 0 || w.applyCalls != 0 {
		t.Errorf("live refusal planned worktrees: %d/%d", w.planCalls, w.applyCalls)
	}
}

func TestUninstallCorruptDatabaseFailsClosed(t *testing.T) {
	w := newUninstallWorld(t)
	w.cfgPath = w.writeConfigFile()
	if err := os.MkdirAll(w.dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	w.writeFile(w.cfg.Server.DB, "this is not a sqlite database\n")
	svc := w.writeServiceFile("platform", true)

	if code := w.run("--yes"); code != 1 {
		t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
	}
	if !strings.Contains(w.errOut.String(), "database") {
		t.Errorf("stderr missing database error:\n%s", w.errOut.String())
	}
	requireExists(t, w.cfgPath)
	requireExists(t, w.cfg.Server.DB)
	requireExists(t, svc)
	if len(w.mgr.calls) != 0 {
		t.Errorf("manager calls = %v, want none", w.mgr.calls)
	}
}

func TestUninstallConfirmation(t *testing.T) {
	t.Run("no terminal without yes", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		cfgPath := w.writeConfigFile()
		if code := w.run(); code != 1 {
			t.Fatalf("uninstall = %d, want 1", code)
		}
		if !strings.Contains(w.out.String(), "Delta Agent uninstall will remove:") ||
			!strings.Contains(w.out.String(), cfgPath) {
			t.Errorf("inventory not printed:\n%s", w.out.String())
		}
		if !strings.Contains(w.errOut.String(), "stdin is not a terminal; pass --yes") {
			t.Errorf("stderr = %q", w.errOut.String())
		}
		requireExists(t, cfgPath)
	})
	t.Run("declined", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		cfgPath := w.writeConfigFile()
		w.confirm = func(string) (bool, error) { return false, nil }
		if code := w.run(); code != 1 {
			t.Fatalf("uninstall = %d, want 1", code)
		}
		if len(w.confirmCalls) != 1 {
			t.Errorf("confirm calls = %d, want 1", len(w.confirmCalls))
		}
		if !strings.Contains(w.out.String(), "Nothing was removed.") {
			t.Errorf("stdout = %q", w.out.String())
		}
		requireExists(t, cfgPath)
	})
	t.Run("confirm error", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		cfgPath := w.writeConfigFile()
		w.confirm = func(string) (bool, error) { return false, errors.New("read failed") }
		if code := w.run(); code != 1 {
			t.Fatalf("uninstall = %d, want 1", code)
		}
		if !strings.Contains(w.errOut.String(), "read failed") {
			t.Errorf("stderr = %q", w.errOut.String())
		}
		requireExists(t, cfgPath)
	})
	t.Run("accepted", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		cfgPath := w.writeConfigFile()
		w.confirm = func(string) (bool, error) { return true, nil }
		if code := w.run(); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		if len(w.confirmCalls) != 1 {
			t.Errorf("confirm calls = %d, want 1", len(w.confirmCalls))
		}
		if !strings.Contains(w.out.String(), "Delta Agent uninstalled.") {
			t.Errorf("stdout = %q", w.out.String())
		}
		requireGone(t, cfgPath)
	})
	t.Run("yes skips prompt", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		cfgPath := w.writeConfigFile()
		w.confirm = func(string) (bool, error) { return false, nil }
		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		if len(w.confirmCalls) != 0 {
			t.Errorf("confirm calls = %d, want 0 with --yes", len(w.confirmCalls))
		}
		requireGone(t, cfgPath)
	})
}

func TestUninstallEmptyIsQuietAndDoesNotCreateConfig(t *testing.T) {
	w := newUninstallWorld(t)
	w.loadConfigOverride = func(ctx context.Context, path string) (config.Config, error) {
		cfg, err := config.LoadReadOnly(path)
		if err != nil {
			return cfg, err
		}
		effective, _, err := effectiveConfig(ctx, cfg)
		return effective, err
	}
	if code := w.run(); code != 0 {
		t.Fatalf("uninstall on empty install = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
	}
	if w.out.String() != "Nothing to uninstall.\n" {
		t.Errorf("empty stdout = %q", w.out.String())
	}
	if w.errOut.Len() != 0 {
		t.Errorf("empty stderr = %q", w.errOut.String())
	}
	requireGone(t, w.cfgPath)
	requireGone(t, filepath.Dir(w.cfgPath))
	requireGone(t, w.dataDir)
	if _, err := os.Stat(w.home); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("empty uninstall created home dir %s (err %v)", w.home, err)
	}
	if w.listCalls != 1 {
		t.Errorf("list-units calls = %d, want 1 (no apply)", w.listCalls)
	}
	if code := w.run("--yes"); code != 0 || !strings.Contains(w.out.String(), "Nothing to uninstall.") {
		t.Errorf("repeated empty uninstall = %d:\n%s", code, w.out.String())
	}
}

func TestUninstallDefaultLoaderCorruptDatabaseFailsClosed(t *testing.T) {
	w := newUninstallWorld(t)
	w.loadConfigOverride = func(ctx context.Context, path string) (config.Config, error) {
		cfg, err := config.LoadReadOnly(path)
		if err != nil {
			return cfg, err
		}
		effective, _, err := effectiveConfig(ctx, cfg)
		return effective, err
	}
	if err := os.MkdirAll(w.dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	w.writeFile(w.cfg.Server.DB, "not a database\n")
	w.writeFile(filepath.Join(w.dataDir, "server.log"), "log\n")

	if code := w.run("--yes"); code != 1 {
		t.Fatalf("uninstall = %d, want 1", code)
	}
	if !strings.Contains(w.errOut.String(), "uninstall: load ") {
		t.Errorf("stderr = %q", w.errOut.String())
	}
	requireGone(t, w.cfgPath)
	requireExists(t, w.dataDir)
	requireExists(t, w.cfg.Server.DB)
	requireExists(t, filepath.Join(w.dataDir, "server.log"))
}

func TestUninstallRepeatedRunIsIdempotent(t *testing.T) {
	w := newUninstallWorld(t)
	w.goos = "darwin"
	cfgPath := w.writeConfigFile()
	svc := w.writeServiceFile("platform", true)
	if code := w.run("--yes"); code != 0 {
		t.Fatalf("first uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
	}
	requireGone(t, cfgPath)
	requireGone(t, svc)
	if code := w.run("--yes"); code != 0 {
		t.Fatalf("second uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
	}
	if w.out.String() != "Nothing to uninstall.\n" {
		t.Errorf("second stdout = %q", w.out.String())
	}
	if len(w.mgr.calls) != 2 {
		t.Errorf("manager calls = %v, want only the first run's unregister/forget", w.mgr.calls)
	}
}

func TestUninstallConfigPathHandling(t *testing.T) {
	t.Run("default removes the config directory", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		w.writeConfigFile()
		extra := filepath.Join(filepath.Dir(w.cfgPath), "notes.txt")
		w.writeFile(extra, "note\n")
		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		if !strings.Contains(w.out.String(), filepath.Dir(w.cfgPath)) {
			t.Errorf("inventory missing config directory:\n%s", w.out.String())
		}
		requireGone(t, filepath.Dir(w.cfgPath))
		requireExists(t, filepath.Dir(filepath.Dir(w.cfgPath)))
	})
	t.Run("default existing directory without config file is removed", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		if err := os.MkdirAll(filepath.Dir(w.cfgPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		requireGone(t, filepath.Dir(w.cfgPath))
	})
	t.Run("custom config removes only the file", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		defaultConfig := w.writeConfigFile()
		customDir := filepath.Join(w.root, "custom-config")
		customConfig := filepath.Join(customDir, "config.toml")
		w.writeFile(customConfig, "custom\n")
		sibling := filepath.Join(customDir, "keep.txt")
		w.writeFile(sibling, "keep\n")
		if code := w.run("--yes", "--config", customConfig); code != 0 {
			t.Fatalf("uninstall --config = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		requireGone(t, customConfig)
		requireExists(t, customDir)
		requireExists(t, sibling)
		requireExists(t, defaultConfig)
	})
	t.Run("explicit default config path removes only the file", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		cfgPath := w.writeConfigFile()
		sibling := filepath.Join(filepath.Dir(cfgPath), "keep.txt")
		w.writeFile(sibling, "keep\n")
		if code := w.run("--yes", "--config", cfgPath); code != 0 {
			t.Fatalf("uninstall --config = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		requireGone(t, cfgPath)
		requireExists(t, filepath.Dir(cfgPath))
		requireExists(t, sibling)
	})
}

func TestUninstallCustomBackupDirOnlyRemovesBackupFiles(t *testing.T) {
	w := newUninstallWorld(t)
	w.goos = "darwin"
	w.cfgPath = w.writeConfigFile()
	backupDir := filepath.Join(w.root, "external-backups")
	w.cfg.Storage.BackupDir = backupDir
	matching := []string{"one.db", "two.db.gz", "three.db.zst"}
	for _, name := range matching {
		w.writeFile(filepath.Join(backupDir, name), "backup\n")
	}
	kept := []string{
		filepath.Join(backupDir, "notes.txt"),
		filepath.Join(backupDir, ".hidden.db"),
		filepath.Join(backupDir, "nested.db", "inside.txt"),
		filepath.Join(backupDir, "nested", "inner.db"),
	}
	for _, p := range kept {
		w.writeFile(p, "keep\n")
	}
	target := filepath.Join(backupDir, "target.txt")
	w.writeFile(target, "target\n")
	link := filepath.Join(backupDir, "link.db")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	kept = append(kept, link, target)

	if code := w.run("--yes"); code != 0 {
		t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
	}
	requireExists(t, backupDir)
	for _, name := range matching {
		requireGone(t, filepath.Join(backupDir, name))
	}
	for _, p := range kept {
		requireExists(t, p)
	}
	requireGone(t, w.cfgPath)
}

func TestUninstallMountSafety(t *testing.T) {
	t.Run("mounted default agent-home view is left", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		view := filepath.Join(w.dataDir, "agent-home")
		secret := filepath.Join(view, "secret.txt")
		other := filepath.Join(w.dataDir, "other.txt")
		sub := filepath.Join(w.dataDir, "sub", "inner.txt")
		w.cfg.AgentUser = config.AgentUserConfig{Name: "platform-agent", HomeView: view}
		w.writeFile(secret, "secret\n")
		w.writeFile(other, "other\n")
		w.writeFile(sub, "sub\n")
		w.mounts[view] = true

		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		out := w.out.String()
		for _, want := range []string{
			"Left in place because these paths are separate mounts:",
			view, "fusermount -u", "sudo umount",
		} {
			if !strings.Contains(out, want) {
				t.Errorf("output missing %q:\n%s", want, out)
			}
		}
		requireExists(t, view)
		requireExists(t, secret)
		requireExists(t, w.dataDir)
		requireGone(t, other)
		requireGone(t, filepath.Dir(sub))
	})

	t.Run("custom mounted view inside data dir protects custom database", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		view := filepath.Join(w.dataDir, "views", "custom-view")
		w.cfg.AgentUser = config.AgentUserConfig{Name: "platform-agent", HomeView: view}
		w.cfg.Server.DB = filepath.Join(view, "delta-agent.db")
		w.mounts[view] = true
		w.seedDB(func(context.Context, *store.Store) {})
		secret := filepath.Join(view, "secret.txt")
		w.writeFile(secret, "secret\n")
		other := filepath.Join(w.dataDir, "other.txt")
		w.writeFile(other, "other\n")

		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		out := w.out.String()
		if !strings.Contains(out, "Left in place because these paths are separate mounts:") ||
			!strings.Contains(out, "fusermount -u") {
			t.Errorf("output missing skipped mount hint:\n%s", out)
		}
		requireExists(t, view)
		requireExists(t, w.cfg.Server.DB)
		requireExists(t, secret)
		requireExists(t, w.dataDir)
		requireGone(t, other)
	})

	t.Run("custom mounted view outside data dir protects custom database", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		view := filepath.Join(w.root, "custom-view")
		w.cfg.AgentUser = config.AgentUserConfig{Name: "platform-agent", HomeView: view}
		w.cfg.Server.DB = filepath.Join(view, "delta-agent.db")
		w.mounts[view] = true
		w.seedDB(func(context.Context, *store.Store) {})
		other := filepath.Join(w.dataDir, "other.txt")
		w.writeFile(other, "other\n")

		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		out := w.out.String()
		if !strings.Contains(out, "Left in place because these paths are separate mounts:") ||
			!strings.Contains(out, view) || !strings.Contains(out, "fusermount -u") {
			t.Errorf("output missing skipped mount hint for %s:\n%s", view, out)
		}
		requireExists(t, view)
		requireExists(t, w.cfg.Server.DB)
		requireGone(t, w.dataDir)
		requireGone(t, other)
	})

	t.Run("data dir root mount keeps the mount point and removes contents", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		a := filepath.Join(w.dataDir, "a.txt")
		b := filepath.Join(w.dataDir, "sub", "b.txt")
		w.writeFile(a, "a\n")
		w.writeFile(b, "b\n")
		w.mounts[w.dataDir] = true

		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		if strings.Contains(w.out.String(), "Left in place because these paths are separate mounts:") {
			t.Errorf("root mount treated as skipped:\n%s", w.out.String())
		}
		requireExists(t, w.dataDir)
		requireGone(t, a)
		requireGone(t, filepath.Dir(b))
		entries, err := os.ReadDir(w.dataDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("data dir root mount still holds %v", entries)
		}
	})

	t.Run("other mounted directory target is left", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		w.cfgPath = w.writeConfigFile()
		containerHome := filepath.Join(w.root, "container-home")
		w.cfg.Container.Home = containerHome
		w.mounts[containerHome] = true
		file := filepath.Join(containerHome, "file.txt")
		w.writeFile(file, "data\n")

		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		if !strings.Contains(w.out.String(), "Left in place because these paths are separate mounts:") ||
			!strings.Contains(w.out.String(), containerHome) {
			t.Errorf("output missing skipped container home:\n%s", w.out.String())
		}
		requireExists(t, containerHome)
		requireExists(t, file)
		requireGone(t, w.cfgPath)
	})

	t.Run("unmounted agent-home candidate is removed", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		view := filepath.Join(w.dataDir, "agent-home")
		w.cfg.AgentUser = config.AgentUserConfig{Name: "platform-agent", HomeView: view}
		w.writeFile(filepath.Join(view, "secret.txt"), "secret\n")

		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		requireGone(t, w.dataDir)
		if strings.Contains(w.out.String(), "Left in place because these paths are separate mounts:") {
			t.Errorf("unmounted directory reported as skipped:\n%s", w.out.String())
		}
	})
}

func TestUninstallSystemdStopsOwnedScopesAndEmptySlices(t *testing.T) {
	w := newUninstallWorld(t)
	w.cfgPath = w.writeConfigFile()
	w.seedDB(func(ctx context.Context, st *store.Store) {
		seedCheckRun(t, st, "tsk_check", "", "ckr_1")
	})
	ownedTask := "delta-agent-task-tsk_a-run_1.scope"
	mark := filepath.Join(w.dataDir, "task-scope", "tsk_a", ownedTask)
	w.writeFile(mark, mark+"\n")
	ownedCheck := "delta-agent-check-tsk_check-ckr_1.scope"
	otherTask := "delta-agent-task-tsk_other-run_2.scope"
	missingCheck := "delta-agent-check-tsk_check-ckr_missing.scope"
	wrongCheck := "delta-agent-check-tsk_other-ckr_1.scope"
	w.scopes = []string{otherTask, ownedTask, ownedCheck, missingCheck, wrongCheck, "random.scope"}
	w.sliceOf[ownedTask] = "deltaagent-tasks.slice"
	w.sliceOf[ownedCheck] = "deltaagent-tasks.slice"
	for _, unit := range []string{otherTask, missingCheck, wrongCheck, "random.scope"} {
		w.sliceOf[unit] = "other.slice"
	}

	if code := w.run("--yes"); code != 0 {
		t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
	}
	if w.errOut.Len() != 0 {
		t.Errorf("stderr: %s", w.errOut.String())
	}
	calls := w.systemctlCalls
	for _, want := range []string{
		"stop " + ownedTask,
		"stop " + ownedCheck,
		"show --property=Slice --value -- " + otherTask,
		"show --property=Slice --value -- " + missingCheck,
		"show --property=Slice --value -- " + wrongCheck,
		"show --property=Slice --value -- random.scope",
		"stop deltaagent-tasks.slice",
		"stop deltaagent.slice",
	} {
		if systemctlCallIndex(calls, want) < 0 {
			t.Errorf("systemctl calls missing %q:\n%s", want, strings.Join(calls, "\n"))
		}
	}
	for _, notWant := range []string{
		"stop " + otherTask, "stop " + missingCheck, "stop " + wrongCheck, "stop random.scope",
		"show --property=Slice --value -- " + ownedTask,
		"show --property=Slice --value -- " + ownedCheck,
	} {
		if systemctlCallIndex(calls, notWant) >= 0 {
			t.Errorf("systemctl calls unexpectedly include %q:\n%s", notWant, strings.Join(calls, "\n"))
		}
	}
	if got := strings.Join(w.scopes, ","); got != strings.Join([]string{otherTask, missingCheck, wrongCheck, "random.scope"}, ",") {
		t.Errorf("remaining scopes = %v", w.scopes)
	}
	if w.listCalls != 2 {
		t.Errorf("list-units calls = %d, want inventory and post-stop relist", w.listCalls)
	}
	requireGone(t, w.dataDir)
	requireGone(t, w.cfgPath)
}

func TestUninstallSystemdSlicesRespectRemainingScopes(t *testing.T) {
	remaining := "delta-agent-task-tsk_other-run_2.scope"
	cases := []struct {
		name      string
		slice     string
		stopTasks bool
		stopTop   bool
	}{
		{name: "scope in unrelated slice", slice: "other.slice", stopTasks: true, stopTop: true},
		{name: "scope in platform-tasks slice", slice: "deltaagent-tasks.slice", stopTasks: false, stopTop: false},
		{name: "scope in platform slice", slice: "deltaagent.slice", stopTasks: true, stopTop: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newUninstallWorld(t)
			w.cfgPath = w.writeConfigFile()
			w.scopes = []string{remaining}
			w.sliceOf[remaining] = tc.slice
			if code := w.run("--yes"); code != 0 {
				t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
			}
			calls := w.systemctlCalls
			if got := systemctlCallIndex(calls, "stop deltaagent-tasks.slice") >= 0; got != tc.stopTasks {
				t.Errorf("stop deltaagent-tasks.slice = %v, want %v:\n%s", got, tc.stopTasks, strings.Join(calls, "\n"))
			}
			if got := systemctlCallIndex(calls, "stop deltaagent.slice") >= 0; got != tc.stopTop {
				t.Errorf("stop deltaagent.slice = %v, want %v:\n%s", got, tc.stopTop, strings.Join(calls, "\n"))
			}
		})
	}
}

func TestUninstallSystemdConservativeOnSliceQueryFailure(t *testing.T) {
	remaining := "delta-agent-task-tsk_other-run_2.scope"
	t.Run("show error skips all slices", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.cfgPath = w.writeConfigFile()
		w.scopes = []string{remaining}
		w.sliceOf[remaining] = "other.slice"
		w.showErr[remaining] = errors.New("show failed")
		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		errOut := w.errOut.String()
		if !strings.Contains(errOut, "cannot read the slice") || !strings.Contains(errOut, "leaving Delta Agent's slices alone") {
			t.Errorf("stderr = %q", errOut)
		}
		for _, slice := range []string{"deltaagent-tasks.slice", "deltaagent.slice"} {
			if systemctlCallIndex(w.systemctlCalls, "stop "+slice) >= 0 {
				t.Errorf("stopped %s despite show failure:\n%s", slice, strings.Join(w.systemctlCalls, "\n"))
			}
		}
		requireGone(t, w.cfgPath)
	})
	t.Run("empty slice answer skips all slices", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.cfgPath = w.writeConfigFile()
		w.scopes = []string{remaining}
		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		if !strings.Contains(w.errOut.String(), "reported no slice") {
			t.Errorf("stderr = %q", w.errOut.String())
		}
		for _, slice := range []string{"deltaagent-tasks.slice", "deltaagent.slice"} {
			if systemctlCallIndex(w.systemctlCalls, "stop "+slice) >= 0 {
				t.Errorf("stopped %s despite empty slice answer:\n%s", slice, strings.Join(w.systemctlCalls, "\n"))
			}
		}
	})
}

func TestUninstallSystemdScopeStopFailure(t *testing.T) {
	unit := "delta-agent-task-tsk_a-run_1.scope"
	t.Run("remaining unit aborts", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.cfgPath = w.writeConfigFile()
		mark := filepath.Join(w.dataDir, "task-scope", "tsk_a", unit)
		w.writeFile(mark, mark+"\n")
		w.scopes = []string{unit}
		w.sliceOf[unit] = "deltaagent-tasks.slice"
		w.stopErr[unit] = errors.New("failed to stop")
		if code := w.run("--yes"); code != 1 {
			t.Fatalf("uninstall = %d, want 1:\n%s", code, w.out.String())
		}
		if !strings.Contains(w.errOut.String(), "stop systemd scope "+unit) {
			t.Errorf("stderr = %q", w.errOut.String())
		}
		if systemctlCallIndex(w.systemctlCalls, "stop deltaagent-tasks.slice") >= 0 {
			t.Errorf("slices stopped after failed scope stop:\n%s", strings.Join(w.systemctlCalls, "\n"))
		}
		requireExists(t, w.cfgPath)
		requireExists(t, w.dataDir)
	})
	t.Run("remaining scopes are still queried after a nil stop", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.cfgPath = w.writeConfigFile()
		unit := "delta-agent-task-tsk_a-run_1.scope"
		mark := filepath.Join(w.dataDir, "task-scope", "tsk_a", unit)
		w.writeFile(mark, mark+"\n")
		w.scopes = []string{unit}
		w.sliceOf[unit] = "deltaagent-tasks.slice"
		// Simulate a stop that reported success but left the scope listed:
		// rawScopes still sees it, so its slice must not be stopped.
		w.onStopScope = func(string) {}
		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		if systemctlCallIndex(w.systemctlCalls, "show --property=Slice --value -- "+unit) < 0 {
			t.Errorf("remaining scope slice not queried:\n%s", strings.Join(w.systemctlCalls, "\n"))
		}
		for _, slice := range []string{"deltaagent-tasks.slice", "deltaagent.slice"} {
			if systemctlCallIndex(w.systemctlCalls, "stop "+slice) >= 0 {
				t.Errorf("stopped %s while %s remains:\n%s", slice, unit, strings.Join(w.systemctlCalls, "\n"))
			}
		}
	})
	t.Run("unit that disappeared is tolerated", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.cfgPath = w.writeConfigFile()
		mark := filepath.Join(w.dataDir, "task-scope", "tsk_a", unit)
		w.writeFile(mark, mark+"\n")
		w.scopes = []string{unit}
		w.sliceOf[unit] = "deltaagent-tasks.slice"
		w.stopErr[unit] = errors.New("no such unit")
		w.stopRemovesOnErr[unit] = true
		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		if systemctlCallIndex(w.systemctlCalls, "stop deltaagent-tasks.slice") < 0 ||
			systemctlCallIndex(w.systemctlCalls, "stop deltaagent.slice") < 0 {
			t.Errorf("slices not stopped after unit vanished:\n%s", strings.Join(w.systemctlCalls, "\n"))
		}
		requireGone(t, w.cfgPath)
		requireGone(t, w.dataDir)
	})
}

func TestUninstallSystemdListFailures(t *testing.T) {
	t.Run("inventory list failure warns and skips systemd cleanup", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.cfgPath = w.writeConfigFile()
		w.listErr = errors.New("no user manager")
		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		errOut := w.errOut.String()
		if !strings.Contains(errOut, "cannot list systemd user scopes") ||
			!strings.Contains(errOut, "skipping systemd scope cleanup") {
			t.Errorf("stderr = %q", errOut)
		}
		if w.listCalls != 1 || len(w.systemctlCalls) != 1 {
			t.Errorf("systemctl calls = %v, want only inventory list", w.systemctlCalls)
		}
		requireGone(t, w.cfgPath)
	})
	t.Run("relist failure warns and leaves slices alone", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.cfgPath = w.writeConfigFile()
		unit := "delta-agent-task-tsk_a-run_1.scope"
		mark := filepath.Join(w.dataDir, "task-scope", "tsk_a", unit)
		w.writeFile(mark, mark+"\n")
		w.scopes = []string{unit}
		w.sliceOf[unit] = "deltaagent-tasks.slice"
		w.listErr = errors.New("manager went away")
		w.listFailAfter = 1
		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		errOut := w.errOut.String()
		if !strings.Contains(errOut, "cannot list systemd user scopes") ||
			!strings.Contains(errOut, "leaving Delta Agent's slices alone") {
			t.Errorf("stderr = %q", errOut)
		}
		if systemctlCallIndex(w.systemctlCalls, "stop "+unit) < 0 {
			t.Errorf("owned scope not stopped:\n%s", strings.Join(w.systemctlCalls, "\n"))
		}
		if systemctlCallIndex(w.systemctlCalls, "stop deltaagent-tasks.slice") >= 0 ||
			systemctlCallIndex(w.systemctlCalls, "stop deltaagent.slice") >= 0 {
			t.Errorf("slices stopped despite relist failure:\n%s", strings.Join(w.systemctlCalls, "\n"))
		}
		requireGone(t, w.cfgPath)
	})
}

func TestUninstallOnlyRemovesPlatformServiceDefinitions(t *testing.T) {
	w := newUninstallWorld(t)
	w.goos = "darwin"
	w.cfgPath = w.writeConfigFile()
	platformSvc := w.writeServiceFile("platform", true)
	altSvc := w.writeServiceFile("alt", true)
	foreignSvc := w.writeServiceFile("foreign", false)
	notes := filepath.Join(w.mgr.dir, "notes.txt")
	w.writeFile(notes, "notes\n")
	atSvc := w.writeServiceFile("bad@name", true)

	if code := w.run("--yes"); code != 0 {
		t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
	}
	if w.errOut.Len() != 0 {
		t.Errorf("stderr: %s", w.errOut.String())
	}
	for _, p := range []string{platformSvc, altSvc, w.cfgPath} {
		requireGone(t, p)
	}
	for _, p := range []string{foreignSvc, notes, atSvc} {
		requireExists(t, p)
	}
	if got := strings.Join(w.mgr.calls, ","); got != "unregister:alt,forget:alt,unregister:platform,forget:platform" {
		t.Errorf("manager calls = %q", got)
	}
}

func TestUninstallServiceManagerUnavailable(t *testing.T) {
	w := newUninstallWorld(t)
	w.goos = "darwin"
	svc := w.writeServiceFile("platform", true)
	w.mgr.usableErr = errors.New("systemd not running")
	if code := w.run("--yes"); code != 0 {
		t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
	}
	errOut := w.errOut.String()
	if !strings.Contains(errOut, "service manager unavailable") ||
		!strings.Contains(errOut, "removing Delta Agent's service definitions without stopping them") {
		t.Errorf("stderr = %q", errOut)
	}
	requireGone(t, svc)
	if len(w.mgr.calls) != 0 {
		t.Errorf("manager calls = %v, want none when unusable", w.mgr.calls)
	}
}

func TestUninstallServiceUnregisterErrorAborts(t *testing.T) {
	w := newUninstallWorld(t)
	w.goos = "darwin"
	w.cfgPath = w.writeConfigFile()
	svc := w.writeServiceFile("platform", true)
	w.mgr.unregisterErr = errors.New("denied")
	if code := w.run("--yes"); code != 1 {
		t.Fatalf("uninstall = %d, want 1", code)
	}
	if !strings.Contains(w.errOut.String(), "stop and disable") ||
		!strings.Contains(w.errOut.String(), "denied") {
		t.Errorf("stderr = %q", w.errOut.String())
	}
	requireExists(t, svc)
	requireExists(t, w.cfgPath)
	if got := strings.Join(w.mgr.calls, ","); got != "unregister:platform" {
		t.Errorf("manager calls = %q", got)
	}
}

// A server started in a terminal kept running and wrote the data directory
// again after uninstall had reported success.
func TestUninstallRunningServer(t *testing.T) {
	world := func(t *testing.T) *uninstallWorld {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		w.cfgPath = w.writeConfigFile()
		w.writeFile(filepath.Join(w.dataDir, "server.log"), "log\n")
		return w
	}
	t.Run("is stopped before anything is removed", func(t *testing.T) {
		w := world(t)
		w.serverPIDValue, w.hostPIDValue = 41, 42
		w.onTerminate = func(pid int) {
			requireExists(t, w.dataDir)
			if pid == 41 {
				w.serverPIDValue = 0
			} else {
				w.hostPIDValue = 0
			}
		}
		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		if fmt.Sprint(w.terminated) != "[41 42]" {
			t.Errorf("terminated = %v, want the server, then its host", w.terminated)
		}
		if !strings.Contains(w.out.String(), "server         pid 41") {
			t.Errorf("inventory does not list the server:\n%s", w.out.String())
		}
		requireGone(t, w.dataDir)
		requireGone(t, w.cfgPath)
	})
	t.Run("a host it started after the inventory goes too", func(t *testing.T) {
		w := world(t)
		w.serverPIDValue = 41
		w.onTerminate = func(pid int) {
			w.serverPIDValue, w.hostPIDValue = 0, 42
			if pid == 42 {
				w.hostPIDValue = 0
			}
		}
		if code := w.run("--yes"); code != 0 || fmt.Sprint(w.terminated) != "[41 42]" {
			t.Errorf("uninstall = %d, terminated %v:\n%s", code, w.terminated, w.errOut.String())
		}
	})
	t.Run("left over without files is still found", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		w.serverPIDValue = 41
		w.onTerminate = func(int) { w.serverPIDValue = 0 }
		if code := w.run("--yes"); code != 0 || len(w.terminated) != 1 {
			t.Errorf("uninstall = %d, terminated %v:\n%s", code, w.terminated, w.errOut.String())
		}
	})
	t.Run("declining leaves it running", func(t *testing.T) {
		w := world(t)
		w.serverPIDValue = 41
		w.confirm = func(string) (bool, error) { return false, nil }
		if code := w.run(); code != 1 || len(w.terminated) != 0 {
			t.Errorf("uninstall = %d, terminated %v", code, w.terminated)
		}
		requireExists(t, w.dataDir)
	})
	t.Run("nothing is removed when it does not stop", func(t *testing.T) {
		w := world(t)
		w.serverPIDValue = 41
		if code := w.run("--yes"); code != 1 || !strings.Contains(w.errOut.String(), "a server still uses") {
			t.Errorf("uninstall = %d: %s", code, w.errOut.String())
		}
		requireExists(t, w.dataDir)
		requireExists(t, w.cfgPath)
	})
	t.Run("nothing is removed when it may not be stopped", func(t *testing.T) {
		w := world(t)
		w.serverPIDValue = 41
		w.terminateErr = errors.New("not permitted")
		if code := w.run("--yes"); code != 1 || !strings.Contains(w.errOut.String(), "stop the server (pid 41)") {
			t.Errorf("uninstall = %d: %s", code, w.errOut.String())
		}
		requireExists(t, w.dataDir)
	})
	t.Run("one without a known pid is refused", func(t *testing.T) {
		w := world(t)
		w.serverLocked = true
		if code := w.run("--yes"); code != 1 || !strings.Contains(w.errOut.String(), "its pid is not known") {
			t.Errorf("uninstall = %d: %s", code, w.errOut.String())
		}
		requireExists(t, w.dataDir)
	})
	t.Run("the service's own server is left to the service", func(t *testing.T) {
		w := world(t)
		w.writeServiceFile("platform", true)
		w.serverPIDValue = 41
		w.mgr.state = serviceState{Running: true, PID: 41}
		w.mgr.onUnregister = func() { w.serverPIDValue = 0 }
		if code := w.run("--yes"); code != 0 || len(w.terminated) != 0 {
			t.Errorf("uninstall = %d, terminated %v:\n%s", code, w.terminated, w.errOut.String())
		}
		if strings.Contains(w.out.String(), "started outside a service") {
			t.Errorf("inventory lists the service's server:\n%s", w.out.String())
		}
		requireGone(t, w.dataDir)
	})
}

func TestUninstallFindsTheLockHolder(t *testing.T) {
	w := newUninstallWorld(t)
	// Nothing listens here.
	w.cfg.Server.Addr = "127.0.0.1:1"
	if heldDatabase(w.cfg) || runningServer(context.Background(), w.cfg) != 0 {
		t.Error("a server without an installation")
	}
	requireGone(t, w.dataDir)
	lock, err := instancelock.AcquireDatabase(w.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !heldDatabase(w.cfg) {
		t.Error("the held database counts as free")
	}
	lock.Release()
	if heldDatabase(w.cfg) {
		t.Error("the released database counts as held")
	}
}

func TestUninstallTerminalHost(t *testing.T) {
	t.Run("stops the host and waits for it to go", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		w.hostPIDValue = 321
		w.hostDiesOnTerminate = true
		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		if len(w.terminated) != 1 || w.terminated[0] != 321 {
			t.Errorf("terminated = %v, want [321]", w.terminated)
		}
		if w.hostPIDValue != 0 {
			t.Errorf("host pid = %d, want 0", w.hostPIDValue)
		}
		if w.sleepCalls != 0 {
			t.Errorf("sleep calls = %d, want 0 when host exits at once", w.sleepCalls)
		}
		for _, socket := range w.hostSockets {
			if socket != w.cfg.Runtime.HostSocket {
				t.Errorf("host socket = %q, want %q", socket, w.cfg.Runtime.HostSocket)
			}
		}
	})
	t.Run("times out after 10s", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		w.cfgPath = w.writeConfigFile()
		w.hostPIDValue = 654
		if code := w.run("--yes"); code != 1 {
			t.Fatalf("uninstall = %d, want 1", code)
		}
		if !strings.Contains(w.errOut.String(), "did not stop within 10s") {
			t.Errorf("stderr = %q", w.errOut.String())
		}
		if len(w.terminated) != 1 || w.terminated[0] != 654 {
			t.Errorf("terminated = %v, want [654]", w.terminated)
		}
		if w.sleepCalls != 100 {
			t.Errorf("sleep calls = %d, want 100 (10s in 100ms steps)", w.sleepCalls)
		}
		requireExists(t, w.cfgPath)
	})
	t.Run("terminate failure while alive aborts", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		w.cfgPath = w.writeConfigFile()
		w.hostPIDValue = 777
		w.terminateErr = errors.New("denied")
		if code := w.run("--yes"); code != 1 {
			t.Fatalf("uninstall = %d, want 1", code)
		}
		if !strings.Contains(w.errOut.String(), "stop terminal host (pid 777)") {
			t.Errorf("stderr = %q", w.errOut.String())
		}
		if len(w.terminated) != 1 || w.terminated[0] != 777 {
			t.Errorf("terminated = %v, want [777]", w.terminated)
		}
		requireExists(t, w.cfgPath)
	})
	t.Run("terminate error after host already exited is tolerated", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		w.hostPIDValue = 778
		w.terminateErr = errors.New("already gone")
		w.hostDiesOnTerminate = true
		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		if len(w.terminated) != 1 || w.terminated[0] != 778 {
			t.Errorf("terminated = %v, want [778]", w.terminated)
		}
	})
}

func TestUninstallManualSteps(t *testing.T) {
	t.Run("custom session and agent user flags", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		w.cfgPath = w.writeConfigFile()
		customView := filepath.Join(w.root, "custom view")
		w.cfg.AgentUser = config.AgentUserConfig{Name: "custom-agent", HomeView: customView}
		w.cfg.Herdr.Session = "my-session"
		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		out := w.out.String()
		for _, want := range []string{
			"herdr session stop my-session",
			"herdr session delete my-session",
			"delta-agent agent-user remove --agent custom-agent --view " + shellArg(customView),
		} {
			if !strings.Contains(out, want) {
				t.Errorf("output missing %q:\n%s", want, out)
			}
		}
	})
	t.Run("the agent user goes before the program it needs", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		w.cfgPath = w.writeConfigFile()
		w.cfg.AgentUser = config.AgentUserConfig{
			Name: "delta-agent-runner", HomeView: filepath.Join(w.dataDir, "agent-home"),
		}
		c := w.cli()
		c.exe = filepath.Join(w.root, "bin", "delta-agent")
		if code := c.run(context.Background(), []string{"--yes"}); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		out := w.out.String()
		remove := strings.Index(out, "delta-agent agent-user remove --agent delta-agent-runner --view "+
			shellArg(filepath.Join(w.dataDir, "agent-home"))+"\n")
		program := strings.Index(out, "rm "+shellArg(c.exe)+"\n")
		if remove < 0 || program < 0 || remove > program {
			t.Errorf("want the agent user's removal, then the program's:\n%s", out)
		}
	})
	t.Run("built-in terminal host names the program and no herdr", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		w.cfgPath = w.writeConfigFile()
		w.cfg.Runtime.Backend = config.BackendDirect
		dir := filepath.Join(w.root, "bin")
		exe, stamp := filepath.Join(dir, "delta-agent"), filepath.Join(dir, installStampName)
		w.writeFile(exe, "program\n")
		sum, err := sha256File(exe)
		if err != nil {
			t.Fatal(err)
		}
		w.writeFile(stamp, sum+"\n")
		c := w.cli()
		c.exe = exe
		if code := c.run(context.Background(), []string{"--yes"}); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		out := w.out.String()
		if want := "rm " + shellArg(exe) + " " + shellArg(stamp); !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
		if strings.Contains(out, "herdr session") {
			t.Errorf("herdr steps printed for the built-in terminal host:\n%s", out)
		}
		if _, err := os.Stat(exe); err != nil {
			t.Errorf("the program is gone: %v", err)
		}
	})
	t.Run("agent user disabled prints only herdr steps", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		w.cfgPath = w.writeConfigFile()
		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		out := w.out.String()
		if strings.Contains(out, "agent-user remove") {
			t.Errorf("agent-user step printed when disabled:\n%s", out)
		}
		if !strings.Contains(out, "herdr session stop delta-agent") {
			t.Errorf("herdr step missing:\n%s", out)
		}
	})
}

func TestUninstallDataTargets(t *testing.T) {
	t.Run("removes database sidecars, ACME state and container home", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		w.cfgPath = w.writeConfigFile()
		dbDir := filepath.Join(w.root, "dbdir")
		w.cfg.Server.DB = filepath.Join(dbDir, "custom.db")
		sidecars := []string{
			w.cfg.Server.DB + "-wal",
			w.cfg.Server.DB + "-shm",
			w.cfg.Server.DB + "-journal",
			w.cfg.Server.DB + ".lock",
			w.cfg.Server.DB + store.CompactOldSuffix,
		}
		for _, p := range sidecars {
			w.writeFile(p, "sidecar\n")
		}
		unrelated := filepath.Join(dbDir, "unrelated.txt")
		w.writeFile(unrelated, "keep\n")
		w.cfg.Server.TLS = config.TLSACME
		w.cfg.Server.ACMEDir = filepath.Join(w.root, "acme")
		acmeFile := filepath.Join(w.cfg.Server.ACMEDir, "cert.pem")
		w.writeFile(acmeFile, "cert\n")
		w.cfg.Container.Home = filepath.Join(w.root, "containers")
		containerFile := filepath.Join(w.cfg.Container.Home, "home.txt")
		w.writeFile(containerFile, "home\n")
		dataFile := filepath.Join(w.dataDir, "data.txt")
		w.writeFile(dataFile, "data\n")

		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		for _, p := range sidecars {
			requireGone(t, p)
		}
		requireExists(t, unrelated)
		requireGone(t, w.cfg.Server.ACMEDir)
		requireGone(t, w.cfg.Container.Home)
		requireGone(t, w.dataDir)
		requireGone(t, w.cfgPath)
	})
	t.Run("keeps custom ACME directory when TLS is off", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		w.cfgPath = w.writeConfigFile()
		w.cfg.Server.TLS = ""
		w.cfg.Server.ACMEDir = filepath.Join(w.root, "acme-manual")
		acmeFile := filepath.Join(w.cfg.Server.ACMEDir, "cert.pem")
		w.writeFile(acmeFile, "cert\n")
		if code := w.run("--yes"); code != 0 {
			t.Fatalf("uninstall = %d:\n%s\n%s", code, w.out.String(), w.errOut.String())
		}
		requireExists(t, w.cfg.Server.ACMEDir)
		requireExists(t, acmeFile)
		requireGone(t, w.cfgPath)
	})
}

func TestUninstallRepositoryErrorsAbort(t *testing.T) {
	t.Run("planning error stops before any removal", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		w.cfgPath = w.writeConfigFile()
		projectDir := t.TempDir()
		w.seedDB(func(ctx context.Context, st *store.Store) {
			w.seedProject(ctx, st, "Atlas", projectDir)
		})
		w.writeFile(filepath.Join(w.dataDir, "server.log"), "log\n")
		svc := w.writeServiceFile("platform", true)
		w.planWorktreesFn = func(_ context.Context, paths, _ []string, _ string) (*worktree.UninstallPlan, error) {
			if len(paths) != 1 || paths[0] != absClean(projectDir) {
				t.Errorf("plan paths = %v, want [%s]", paths, absClean(projectDir))
			}
			return nil, errors.New("git inspect failed")
		}
		if code := w.run("--yes"); code != 1 {
			t.Fatalf("uninstall = %d, want 1", code)
		}
		errOut := w.errOut.String()
		if !strings.Contains(errOut, "plan repository cleanup") || !strings.Contains(errOut, "git inspect failed") {
			t.Errorf("stderr = %q", errOut)
		}
		if w.planCalls != 1 || w.applyCalls != 0 {
			t.Errorf("plan/apply calls = %d/%d, want 1/0", w.planCalls, w.applyCalls)
		}
		requireExists(t, w.cfgPath)
		requireExists(t, w.dataDir)
		requireExists(t, w.cfg.Server.DB)
		requireExists(t, svc)
		if len(w.mgr.calls) != 0 || len(w.terminated) != 0 {
			t.Errorf("plan error still acted: mgr=%v terminated=%v", w.mgr.calls, w.terminated)
		}
	})
	t.Run("apply error stops before runtime, data and config removal", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		w.cfgPath = w.writeConfigFile()
		w.seedDB(func(ctx context.Context, st *store.Store) {
			w.seedProject(ctx, st, "Atlas", t.TempDir())
		})
		serverLog := filepath.Join(w.dataDir, "server.log")
		w.writeFile(serverLog, "log\n")
		pricing := w.cfg.Pricing.CachePath
		w.writeFile(pricing, "prices\n")
		logPath, err := herdr.SessionLogPath(w.cfg.Herdr.Session)
		if err != nil {
			t.Fatal(err)
		}
		w.writeFile(logPath, "herdr log\n")
		svc := w.writeServiceFile("platform", true)

		plan := &worktree.UninstallPlan{Repos: []worktree.UninstallRepo{{
			Root: t.TempDir(),
			Worktrees: []worktree.UninstallWorktree{{
				Path: filepath.Join(t.TempDir(), "wt"), Branch: "platform/tsk_x",
			}},
		}}}
		w.planWorktreesFn = func(context.Context, []string, []string, string) (*worktree.UninstallPlan, error) {
			return plan, nil
		}
		w.applyWorktreesFn = func(context.Context, *worktree.UninstallPlan) error {
			return errors.New("remove failed")
		}
		if code := w.run("--yes"); code != 1 {
			t.Fatalf("uninstall = %d, want 1", code)
		}
		errOut := w.errOut.String()
		if !strings.Contains(errOut, "repository cleanup") || !strings.Contains(errOut, "remove failed") {
			t.Errorf("stderr = %q", errOut)
		}
		if w.planCalls != 1 || w.applyCalls != 1 {
			t.Errorf("plan/apply calls = %d/%d, want 1/1", w.planCalls, w.applyCalls)
		}
		if w.appliedPlan != plan {
			t.Errorf("applied plan = %p, want %p", w.appliedPlan, plan)
		}
		requireGone(t, svc)
		requireExists(t, w.dataDir)
		requireExists(t, w.cfg.Server.DB)
		requireExists(t, serverLog)
		requireExists(t, pricing)
		requireExists(t, logPath)
		requireExists(t, w.cfgPath)
	})
	t.Run("ACL strip error stops before runtime, data and config removal", func(t *testing.T) {
		w := newUninstallWorld(t)
		w.goos = "darwin"
		w.cfgPath = w.writeConfigFile()
		w.cfg.AgentUser = config.AgentUserConfig{
			Name: "delta-agent-runner", HomeView: filepath.Join(w.dataDir, "agent-home"),
		}
		projectDir := t.TempDir()
		w.seedDB(func(ctx context.Context, st *store.Store) {
			w.seedProject(ctx, st, "Atlas", projectDir)
		})
		serverLog := filepath.Join(w.dataDir, "server.log")
		w.writeFile(serverLog, "log\n")
		w.stripErr = errors.New("setfacl denied")

		if code := w.run("--yes"); code != 1 {
			t.Fatalf("uninstall = %d, want 1", code)
		}
		if !strings.Contains(w.errOut.String(), "strip agent-user ACLs") ||
			!strings.Contains(w.errOut.String(), "setfacl denied") {
			t.Errorf("stderr = %q", w.errOut.String())
		}
		if w.stripCalls != 1 {
			t.Errorf("strip calls = %d, want 1", w.stripCalls)
		}
		requireExists(t, w.dataDir)
		requireExists(t, serverLog)
		requireExists(t, w.cfg.Server.DB)
		requireExists(t, w.cfgPath)
	})
}

func TestUninstallFlagErrors(t *testing.T) {
	w := newUninstallWorld(t)
	ctx := context.Background()

	cli := w.cli()
	if code := cli.run(ctx, []string{"--help"}); code != 0 {
		t.Fatalf("--help = %d, want 0", code)
	}
	if !strings.Contains(w.errOut.String(), "Usage:") || !strings.Contains(w.errOut.String(), "delta-agent uninstall") {
		t.Errorf("help output = %q", w.errOut.String())
	}

	for _, tc := range []struct {
		name string
		args []string
		code int
		want string
	}{
		{name: "unknown flag", args: []string{"--bogus"}, code: 2, want: "flag provided but not defined"},
		{name: "extra argument", args: []string{"extra"}, code: 2, want: `unexpected argument "extra"`},
		{name: "empty config", args: []string{"--config="}, code: 2, want: "--config needs a path"},
		{name: "blank config", args: []string{"--config", "   "}, code: 2, want: "--config needs a path"},
	} {
		w.out.Reset()
		w.errOut.Reset()
		if code := w.cli().run(ctx, tc.args); code != tc.code {
			t.Errorf("%s: code = %d, want %d", tc.name, code, tc.code)
		}
		if !strings.Contains(w.errOut.String(), tc.want) {
			t.Errorf("%s: stderr = %q, want %q", tc.name, w.errOut.String(), tc.want)
		}
	}

	noPath := w.cli()
	noPath.configPath = nil
	w.out.Reset()
	w.errOut.Reset()
	if code := noPath.run(ctx, []string{"--yes"}); code != 1 || !strings.Contains(w.errOut.String(), "no default configuration path") {
		t.Errorf("nil configPath: code = %d, stderr = %q", code, w.errOut.String())
	}

	noLoader := w.cli()
	noLoader.loadConfig = nil
	w.out.Reset()
	w.errOut.Reset()
	if code := noLoader.run(ctx, []string{"--yes"}); code != 1 || !strings.Contains(w.errOut.String(), "no configuration loader") {
		t.Errorf("nil loadConfig: code = %d, stderr = %q", code, w.errOut.String())
	}
}
