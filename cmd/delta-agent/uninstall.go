package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"sort"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/instancelock"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/termhost"
	"deltaagent.app/delta-agent/internal/worktree"
)

// delta-agent uninstall removes this machine's Delta Agent installation: the login
// service, a server started in a terminal, the built-in terminal host, Delta
// Agent's systemd scopes and slices,
// agent-user ACLs, task worktrees and their branches, .delta-agent-artifacts folders,
// runtime files, the data directory and config.toml. It never stops
// herdr; the manual steps it prints say how.
//
// Refusing while tasks are starting, running, waiting or need input keeps a
// live agent's workspace and database from disappearing under it. A mounted
// agent-home bindfs view is never crossed: the uninstall skips mounted paths
// and leaves them for a person to unmount.

const uninstallUsage = `Usage:
  delta-agent uninstall [--yes] [--keep-data] [--config PATH]

Removes Delta Agent from this machine: the login service, the built-in terminal
host, Delta Agent's systemd scopes and empty slices, agent-user ACLs, task
worktrees and their branches, .delta-agent-artifacts folders, runtime files,
the data directory and config.toml. A server started in a terminal is stopped
first. It refuses while a task is starting, running, waiting or needs input.

  --yes          remove without asking (required when stdin is not a terminal)
  --keep-data    keep the database, backups, secrets key, worktrees, task-scope,
                 container/home directories, ACME state, tool-calls, samples and
                 move; still removes config, services, logs, locks, pricing cache,
                 minted sign-ins, runner staging and .delta-agent-artifacts
  --config PATH  configuration file (default ~/.config/delta-agent/config.toml);
                 an explicit --config removes only that file, not its folder

The delta-agent program itself stays: the command prints how to remove it. Delta
Agent never stops herdr: where that runs the agents, it prints the herdr session
stop/delete commands, and with an agent user the delta-agent agent-user remove
command, to run yourself.
`

// uninstallCLI is what uninstall needs from its surroundings, so tests can
// supply a fake service manager, systemctl, store, clock and terminal.
type uninstallCLI struct {
	out, errOut io.Writer
	getenv      func(string) string
	goos        string
	// exe is the running program, which uninstall leaves in place and names;
	// empty when it is unknown.
	exe string
	// configPath is config.toml's default path when --config is not given.
	configPath func() (string, error)
	// loadConfig reads the configuration without creating a missing file.
	loadConfig func(context.Context, string) (config.Config, error)
	// openStore opens an existing database read-only.
	openStore func(context.Context, string) (*store.Store, error)
	// mgr is nil on a system without a supported service manager.
	mgr serviceManager
	// systemctl runs this account's systemctl command; args omit --user.
	systemctl func(ctx context.Context, args ...string) (string, error)
	hostPID   func(socket string) int
	// serverPID is the server that runs on cfg's database, 0 without one or
	// when its pid is unknown; dbLocked reports whether one holds that database.
	serverPID func(context.Context, config.Config) int
	dbLocked  func(config.Config) bool
	terminate func(pid int) error
	sleep     func(time.Duration)
	now       func() time.Time
	// confirm asks before removing anything; nil means stdin is not a terminal.
	confirm          func(prompt string) (bool, error)
	isMount          func(path string) bool
	planWorktrees    func(ctx context.Context, projectPaths, taskIDs []string, worktreeRoot string) (*worktree.UninstallPlan, error)
	applyWorktrees   func(context.Context, *worktree.UninstallPlan) error
	stripAgentAccess func(context.Context, config.Config, []string) error
}

// defaultUninstallCLI wires uninstall to this machine's real services.
func defaultUninstallCLI() uninstallCLI {
	cli := uninstallCLI{
		out:        os.Stdout,
		errOut:     os.Stderr,
		getenv:     os.Getenv,
		goos:       hostOS,
		configPath: config.DefaultPath,
		loadConfig: func(ctx context.Context, path string) (config.Config, error) {
			cfg, err := config.LoadReadOnly(path)
			if err != nil {
				return cfg, err
			}
			effective, _, err := effectiveConfig(ctx, cfg)
			if err != nil {
				return cfg, err
			}
			return effective, nil
		},
		openStore: store.OpenReadOnly,
		mgr:       newServiceManager(hostOS, os.Getenv, execService),
		systemctl: func(ctx context.Context, args ...string) (string, error) {
			return execService(ctx, "systemctl", append([]string{"--user"}, args...)...)
		},
		hostPID:          termhost.PID,
		serverPID:        runningServer,
		dbLocked:         heldDatabase,
		terminate:        terminate,
		sleep:            time.Sleep,
		now:              time.Now,
		isMount:          isMountPoint,
		planWorktrees:    worktree.PlanUninstall,
		applyWorktrees:   worktree.ApplyUninstall,
		stripAgentAccess: orchestrator.StripAgentAccess,
	}
	cli.exe, _ = os.Executable()
	if isTerminal(os.Stdin) {
		cli.confirm = func(prompt string) (bool, error) {
			fmt.Fprint(os.Stdout, prompt)
			line, err := bufio.NewReader(os.Stdin).ReadString('\n')
			if err != nil && !errors.Is(err, io.EOF) {
				return false, err
			}
			answer := strings.ToLower(strings.TrimSpace(line))
			return answer == "y" || answer == "yes", nil
		}
	}
	return cli
}

func runUninstall(args []string) {
	os.Exit(defaultUninstallCLI().run(context.Background(), args))
}

// fillDefaults keeps zero fields in a hand-built CLI from panicking.
func (c *uninstallCLI) fillDefaults() {
	if c.out == nil {
		c.out = os.Stdout
	}
	if c.errOut == nil {
		c.errOut = os.Stderr
	}
	if c.getenv == nil {
		c.getenv = os.Getenv
	}
	if c.goos == "" {
		c.goos = hostOS
	}
	if c.openStore == nil {
		c.openStore = store.OpenReadOnly
	}
	if c.systemctl == nil {
		c.systemctl = func(ctx context.Context, args ...string) (string, error) {
			return execService(ctx, "systemctl", append([]string{"--user"}, args...)...)
		}
	}
	if c.hostPID == nil {
		c.hostPID = termhost.PID
	}
	if c.serverPID == nil {
		c.serverPID = runningServer
	}
	if c.dbLocked == nil {
		c.dbLocked = heldDatabase
	}
	if c.terminate == nil {
		c.terminate = terminate
	}
	if c.sleep == nil {
		c.sleep = time.Sleep
	}
	if c.now == nil {
		c.now = time.Now
	}
	if c.isMount == nil {
		c.isMount = isMountPoint
	}
	if c.planWorktrees == nil {
		c.planWorktrees = worktree.PlanUninstall
	}
	if c.applyWorktrees == nil {
		c.applyWorktrees = worktree.ApplyUninstall
	}
	if c.stripAgentAccess == nil {
		c.stripAgentAccess = orchestrator.StripAgentAccess
	}
}

func (c uninstallCLI) run(ctx context.Context, args []string) int {
	c.fillDefaults()
	fs := flag.NewFlagSet("uninstall", flag.ContinueOnError)
	fs.SetOutput(c.errOut)
	fs.Usage = func() { fmt.Fprint(c.errOut, uninstallUsage) }
	keepData := fs.Bool("keep-data", false, "keep the database, backups, secrets key and worktrees")
	yes := fs.Bool("yes", false, "remove without asking")
	cfgFlag := fs.String("config", "", "configuration file")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(c.errOut, "uninstall: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	configGiven := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "config" {
			configGiven = true
		}
	})
	var cfgPath string
	defaultConfig := false
	if configGiven {
		if strings.TrimSpace(*cfgFlag) == "" {
			fmt.Fprintln(c.errOut, "uninstall: --config needs a path")
			return 2
		}
		path := config.Expand(strings.TrimSpace(*cfgFlag))
		abs, err := filepath.Abs(path)
		if err != nil {
			fmt.Fprintf(c.errOut, "uninstall: resolve --config: %v\n", err)
			return 1
		}
		cfgPath = abs
	} else {
		if c.configPath == nil {
			fmt.Fprintln(c.errOut, "uninstall: no default configuration path")
			return 1
		}
		path, err := c.configPath()
		if err != nil {
			fmt.Fprintf(c.errOut, "uninstall: locate configuration: %v\n", err)
			return 1
		}
		if strings.TrimSpace(path) == "" {
			fmt.Fprintln(c.errOut, "uninstall: the default configuration path is empty")
			return 1
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			fmt.Fprintf(c.errOut, "uninstall: resolve configuration: %v\n", err)
			return 1
		}
		cfgPath = abs
		defaultConfig = os.Getenv("DELTA_AGENT_CONFIG") == ""
	}
	if c.loadConfig == nil {
		fmt.Fprintln(c.errOut, "uninstall: no configuration loader")
		return 1
	}
	cfg, err := c.loadConfig(ctx, cfgPath)
	if err != nil {
		fmt.Fprintf(c.errOut, "uninstall: load %s: %v\n", cfgPath, err)
		return 1
	}
	plan, err := c.buildPlan(ctx, cfg, cfgPath, defaultConfig, *keepData)
	if err != nil {
		var live *liveTasksError
		if errors.As(err, &live) {
			fmt.Fprintf(c.errOut, "uninstall: %d task%s live; stop or settle them first:\n",
				len(live.tasks), plural(len(live.tasks)))
			for _, t := range live.tasks {
				fmt.Fprintf(c.errOut, "  %s  %s  %s\n", t.ID, t.Status, t.Title)
			}
			return 1
		}
		fmt.Fprintf(c.errOut, "uninstall: %v\n", err)
		return 1
	}
	if plan.empty() {
		fmt.Fprintln(c.out, "Nothing to uninstall.")
		return 0
	}
	plan.printInventory(c.out)
	if !*yes {
		if c.confirm == nil {
			fmt.Fprintln(c.errOut, "uninstall: stdin is not a terminal; pass --yes to remove without asking")
			return 1
		}
		ok, err := c.confirm("Remove everything listed above? [y/N] ")
		if err != nil {
			fmt.Fprintf(c.errOut, "uninstall: %v\n", err)
			return 1
		}
		if !ok {
			fmt.Fprintln(c.out, "Nothing was removed.")
			return 1
		}
	}
	if err := c.apply(ctx, plan); err != nil {
		fmt.Fprintf(c.errOut, "uninstall: %v\n", err)
		return 1
	}
	fmt.Fprintln(c.out, "Delta Agent uninstalled.")
	if plan.keepData {
		fmt.Fprintf(c.out, "Kept data in %s: database, backups, secrets key, worktrees, task-scope, container-home, task-homes, agent-signins, sandbox-homes, agent-home, ACME, container, tool-calls, samples and move.\n",
			plan.cfg.Storage.DataDir)
	}
	if len(plan.skipped) > 0 {
		fmt.Fprintln(c.out, "Left in place because these paths are separate mounts:")
		for _, path := range plan.skipped {
			fmt.Fprintf(c.out, "  %s\n", path)
		}
		fmt.Fprintln(c.out, "Unmount and remove them yourself, for example:")
		for _, path := range plan.skipped {
			fmt.Fprintf(c.out, "  fusermount -u %s   # or: sudo umount %s\n", shellArg(path), shellArg(path))
		}
	}
	plan.printManualSteps(c.out, c.exe)
	return 0
}

// liveTasksError refuses an uninstall while work is live.
type liveTasksError struct{ tasks []model.Task }

func (e *liveTasksError) Error() string {
	ids := make([]string, len(e.tasks))
	for i, t := range e.tasks {
		ids[i] = t.ID + " (" + string(t.Status) + ")"
	}
	return "live tasks: " + strings.Join(ids, ", ")
}

// uninstallService is one Platform-written login service definition.
type uninstallService struct {
	Name string
	File string
	Desc string
}

// uninstallTarget is one file or directory tree uninstall removes.
type uninstallTarget struct {
	Path  string
	Label string
	Dir   bool
}

// uninstallPlan is the complete inventory uninstall lists before removing.
type uninstallPlan struct {
	cfg           config.Config
	cfgPath       string
	defaultConfig bool
	keepData      bool

	configFileExists bool
	configDirExists  bool

	services []uninstallService
	// serverPID is a server running outside the services, 0 without one.
	serverPID  int
	hostPID    int
	hostSocket string

	scopeListed bool
	scopes      []string

	artifactDirs []string
	aclPaths     []string
	worktrees    *worktree.UninstallPlan

	runtimeTargets []uninstallTarget
	dataTargets    []uninstallTarget

	// protectedViews are candidate bindfs view paths; only those that are
	// mounted at apply time protect paths beneath them.
	protectedViews []string
	skipped        []string
}

func (p *uninstallPlan) empty() bool {
	if p.configFileExists || p.configDirExists || p.serverPID > 0 || p.hostPID > 0 || len(p.services) > 0 ||
		len(p.scopes) > 0 || len(p.artifactDirs) > 0 || len(p.aclPaths) > 0 ||
		len(p.runtimeTargets) > 0 || len(p.dataTargets) > 0 {
		return false
	}
	return p.worktrees == nil || p.worktrees.Empty()
}

func (p *uninstallPlan) printInventory(w io.Writer) {
	fmt.Fprintln(w, "Delta Agent uninstall will remove:")
	if p.defaultConfig {
		if p.configDirExists {
			fmt.Fprintf(w, "  configuration  %s (and its directory %s)\n", p.cfgPath, filepath.Dir(p.cfgPath))
		} else if p.configFileExists {
			fmt.Fprintf(w, "  configuration  %s\n", p.cfgPath)
		}
	} else if p.configFileExists {
		fmt.Fprintf(w, "  configuration  %s\n", p.cfgPath)
	}
	for _, s := range p.services {
		fmt.Fprintf(w, "  service        %s (%s)\n", s.Desc, s.File)
	}
	if p.serverPID > 0 {
		fmt.Fprintf(w, "  server         pid %d, started outside a service (stopped first)\n", p.serverPID)
	}
	if p.hostPID > 0 {
		fmt.Fprintf(w, "  terminal host  pid %d at %s\n", p.hostPID, p.hostSocket)
	}
	if p.scopeListed {
		for _, unit := range p.scopes {
			fmt.Fprintf(w, "  systemd scope  %s\n", unit)
		}
		fmt.Fprintln(w, "  systemd slices deltaagent-tasks.slice, deltaagent.slice (stopped when empty)")
	}
	for _, dir := range p.artifactDirs {
		fmt.Fprintf(w, "  project        %s\n", dir)
	}
	if len(p.aclPaths) > 0 {
		fmt.Fprintf(w, "  agent ACLs     remove %s grants from:\n", p.cfg.AgentUser.Name)
		for _, path := range p.aclPaths {
			fmt.Fprintf(w, "                   %s\n", path)
		}
	}
	if p.worktrees != nil {
		for _, repo := range p.worktrees.Repos {
			for _, wt := range repo.Worktrees {
				extra := ""
				if wt.Branch != "" {
					extra += " (branch " + wt.Branch + ")"
				}
				if wt.Missing {
					extra += " (missing; prune registration)"
				}
				if wt.Locked {
					extra += " (locked)"
				}
				fmt.Fprintf(w, "  worktree       %s%s\n", wt.Path, extra)
			}
			for _, branch := range repo.Branches {
				fmt.Fprintf(w, "  branch         %s in %s\n", branch, repo.Root)
			}
		}
	}
	for _, t := range p.runtimeTargets {
		fmt.Fprintf(w, "  %-14s %s  %s\n", "runtime", t.Label, t.Path)
	}
	for _, t := range p.dataTargets {
		fmt.Fprintf(w, "  %-14s %s  %s\n", "data", t.Label, t.Path)
	}
	if p.keepData {
		fmt.Fprintf(w, "Data under %s is kept (database, backups, secrets key, worktrees, task-scope,\n"+
			"container-home, task-homes, agent-signins, sandbox-homes, agent-home, ACME, container, tool-calls, samples and move).\n", p.cfg.Storage.DataDir)
	}
}

func (p *uninstallPlan) printManualSteps(w io.Writer, exe string) {
	if exe == "" && p.cfg.Runtime.Direct() && !p.cfg.AgentUser.Enabled() {
		return
	}
	fmt.Fprintln(w, "\nManual cleanup still needed:")
	// An install that only used the built-in terminal host has no herdr.
	if !p.cfg.Runtime.Direct() {
		session := strings.TrimSpace(p.cfg.Herdr.Session)
		if session == "" {
			session = "delta-agent"
		}
		fmt.Fprintln(w, "  herdr is never stopped by Delta Agent; stop its session yourself when its agents are done:")
		fmt.Fprintf(w, "    herdr session stop %s\n", shellArg(session))
		fmt.Fprintf(w, "    herdr session delete %s   # optional: also delete the session\n", shellArg(session))
	}
	if p.cfg.AgentUser.Enabled() {
		// config.toml is gone by now, so the command names both.
		fmt.Fprintf(w, "  remove the agent user %s, its sudo rule and bindfs home view:\n", p.cfg.AgentUser.Name)
		fmt.Fprintf(w, "    delta-agent agent-user remove --agent %s --view %s\n",
			shellArg(p.cfg.AgentUser.Name), shellArg(absClean(agentUserView(p.cfg))))
	}
	// Last: the step above needs the program.
	if exe != "" {
		fmt.Fprintln(w, "  the delta-agent program itself is still installed; remove it with:")
		switch kind, dir := detectInstall(exe, debug.ReadBuildInfo, sha256File); kind {
		case installScript:
			fmt.Fprintf(w, "    rm %s %s\n", shellArg(filepath.Join(dir, "delta-agent")), shellArg(filepath.Join(dir, installStampName)))
		case installHomebrew:
			fmt.Fprintln(w, "    brew uninstall delta-agent")
		default:
			fmt.Fprintf(w, "    rm %s\n", shellArg(exe))
		}
	}
}

// buildPlan inspects everything without changing it.
func (c uninstallCLI) buildPlan(ctx context.Context, cfg config.Config, cfgPath string, defaultConfig, keepData bool) (*uninstallPlan, error) {
	p := &uninstallPlan{cfg: cfg, cfgPath: cfgPath, defaultConfig: defaultConfig, keepData: keepData}
	p.protectedViews = agentHomeViews(cfg)

	services, err := c.scanServices()
	if err != nil {
		return nil, err
	}
	p.services = services
	if p.serverPID, err = c.outsideServer(ctx, cfg, services); err != nil {
		return nil, err
	}

	projects, taskIDs, scopes, scopeListed, err := c.inspectDatabase(ctx, cfg)
	if err != nil {
		return nil, err
	}
	p.scopes, p.scopeListed = scopes, scopeListed

	projectPaths := projectPathsOf(projects)
	if !keepData {
		wts, err := c.planWorktrees(ctx, projectPaths, taskIDs, cfg.Git.WorktreeRoot)
		if err != nil {
			return nil, fmt.Errorf("plan repository cleanup: %w", err)
		}
		p.worktrees = wts
	}
	for _, root := range projectPaths {
		art := filepath.Join(root, artifacts.WorkDir)
		_, err := os.Lstat(art)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("inspect project artifacts %s: %w", art, err)
		}
		p.artifactDirs = append(p.artifactDirs, art)
	}
	if !keepData && cfg.AgentUser.Enabled() {
		p.aclPaths = aclPathsOf(projectPaths, p.worktrees)
	}

	if p.runtimeTargets, err = c.planRuntimeTargets(cfg); err != nil {
		return nil, err
	}
	if !keepData {
		if p.dataTargets, err = c.planDataTargets(cfg); err != nil {
			return nil, err
		}
	}

	p.hostSocket = cfg.Runtime.HostSocket
	if p.hostSocket != "" {
		if pid := c.hostPID(p.hostSocket); pid > 0 {
			p.hostPID = pid
		}
	}

	if _, err := os.Lstat(cfgPath); err == nil {
		p.configFileExists = true
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("inspect configuration %s: %w", cfgPath, err)
	}
	if defaultConfig {
		if _, err := os.Lstat(filepath.Dir(cfgPath)); err == nil {
			p.configDirExists = true
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("inspect configuration directory %s: %w", filepath.Dir(cfgPath), err)
		}
	}
	return p, nil
}

// outsideServer is the pid of a server on cfg's database that none of the
// services runs, or 0. One without a known pid cannot be stopped, and removing
// its files would only make it write them again, so that is an error.
func (c uninstallCLI) outsideServer(ctx context.Context, cfg config.Config, services []uninstallService) (int, error) {
	pid := c.serverPID(ctx, cfg)
	if pid <= 0 && !c.dbLocked(cfg) {
		return 0, nil
	}
	for _, svc := range services {
		// A state that cannot be read leaves the server listed; removing the
		// service still ends it.
		if st, err := c.mgr.State(ctx, svc.Name); err == nil && st.Running && (pid <= 0 || st.PID == pid) {
			return 0, nil
		}
	}
	if pid <= 0 {
		return 0, fmt.Errorf("a Delta Agent server still uses %s, but its pid is not known; stop it first", cfg.Server.DB)
	}
	return pid, nil
}

// runningServer is the pid of the server on cfg's database: the one that
// answers on cfg's address for it, also after its files were deleted under
// it, else the holder of the database lock.
func runningServer(ctx context.Context, cfg config.Config) int {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if db, pid := platformHealth(ctx, cfg.Server.Addr); db != "" && pid > 0 && sameFile(db, cfg.Server.DB) {
		return pid
	}
	if !heldDatabase(cfg) {
		return 0
	}
	return databaseLockHolder(cfg)
}

// heldDatabase is databaseLocked without creating the lock file.
func heldDatabase(cfg config.Config) bool {
	if _, err := os.Lstat(cfg.Server.DB + ".lock"); err != nil {
		return false
	}
	return databaseLocked(cfg)
}

// scanServices finds every Platform-written definition in the manager's dir.
func (c uninstallCLI) scanServices() ([]uninstallService, error) {
	if c.mgr == nil {
		return nil, nil
	}
	dir := c.mgr.Dir()
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read service definitions in %s: %w", dir, err)
	}
	var out []uninstallService
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := c.mgr.NameOf(entry.Name())
		if name == "" || checkServiceName(name) != nil {
			continue
		}
		file := c.mgr.File(name)
		data, err := os.ReadFile(file)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read service definition %s: %w", file, err)
		}
		if _, ok := c.mgr.Parse(data); !ok {
			continue
		}
		desc := "systemd user service " + c.mgr.Unit(name)
		if c.mgr.Kind() == "launchd" {
			desc = "launchd agent " + c.mgr.Unit(name)
		}
		out = append(out, uninstallService{Name: name, File: file, Desc: desc})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// inspectDatabase reads live tasks, projects, task ids and check-scope ownership from
// the database read-only if it exists. It closes the database before
// returning so git planning never runs beside the connection.
func (c uninstallCLI) inspectDatabase(ctx context.Context, cfg config.Config) (projects []model.Project, taskIDs, scopes []string, scopeListed bool, err error) {
	st, err := c.openDatabaseForPlan(ctx, cfg.Server.DB)
	if err != nil {
		return nil, nil, nil, false, err
	}
	if st != nil {
		defer func() {
			if closeErr := st.Close(); err == nil && closeErr != nil {
				err = fmt.Errorf("close database: %w", closeErr)
			}
		}()
	}
	if st != nil {
		live, err := st.ListTasks(ctx, store.TaskFilter{Statuses: []model.TaskStatus{
			model.TaskStarting, model.TaskRunning, model.TaskNeedsInput, model.TaskWaiting,
		}})
		if err != nil {
			return nil, nil, nil, false, fmt.Errorf("list live tasks: %w", err)
		}
		if len(live) > 0 {
			return nil, nil, nil, false, &liveTasksError{tasks: live}
		}
		projects, err = st.ListProjects(ctx, store.ProjectFilter{IncludeArchived: true})
		if err != nil {
			return nil, nil, nil, false, fmt.Errorf("list projects: %w", err)
		}
		tasks, err := st.ListTasks(ctx, store.TaskFilter{})
		if err != nil {
			return nil, nil, nil, false, fmt.Errorf("list tasks: %w", err)
		}
		for _, task := range tasks {
			taskIDs = append(taskIDs, task.ID)
		}
	}
	if c.goos == "linux" {
		units, listErr := c.rawScopes(ctx)
		if listErr != nil {
			fmt.Fprintf(c.errOut, "uninstall: cannot list systemd user scopes: %v; skipping systemd scope cleanup\n", listErr)
		} else {
			scopeListed = true
			seen := make(map[string]bool)
			for _, unit := range units {
				owned, ownErr := ownedSystemdScope(ctx, cfg, st, unit)
				if ownErr != nil {
					return nil, nil, nil, false, ownErr
				}
				if owned && !seen[unit] {
					seen[unit] = true
					scopes = append(scopes, unit)
				}
			}
		}
	}
	return projects, taskIDs, scopes, scopeListed, nil
}

// openDatabaseForPlan opens cfg's database read-only when the file exists.
func (c uninstallCLI) openDatabaseForPlan(ctx context.Context, path string) (*store.Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, nil
	}
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect database %s: %w", path, err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("database %s is a directory", path)
	}
	st, err := c.openStore(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("open database %s read-only: %w", path, err)
	}
	return st, nil
}

// rawScopes lists this account's systemd scope units.
func (c uninstallCLI) rawScopes(ctx context.Context) ([]string, error) {
	out, err := c.systemctl(ctx, "list-units", "--type=scope", "--all", "--no-legend", "--plain")
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var units []string
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		unit := ""
		for _, field := range fields {
			if strings.HasSuffix(field, ".scope") {
				unit = field
				break
			}
		}
		if unit == "" || seen[unit] {
			continue
		}
		seen[unit] = true
		units = append(units, unit)
	}
	return units, nil
}

// ownedSystemdScope reports whether unit is a Delta Agent scope from this data
// directory or a check run recorded in this database.
func ownedSystemdScope(ctx context.Context, cfg config.Config, st *store.Store, unit string) (bool, error) {
	if taskID, _, ok := orchestrator.ParseTaskScopeUnit(unit); ok {
		return orchestrator.OwnsTaskScope(cfg.Storage.DataDir, taskID, unit), nil
	}
	taskID, checkRunID, ok := orchestrator.ParseCheckScopeUnit(unit)
	if !ok || st == nil {
		return false, nil
	}
	if _, err := st.GetTask(ctx, taskID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, fmt.Errorf("read task %s for check scope %s: %w", taskID, unit, err)
	}
	run, err := st.GetCheckRun(ctx, checkRunID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, fmt.Errorf("read check run %s for scope %s: %w", checkRunID, unit, err)
	}
	return run.TaskID == taskID, nil
}

func projectPathsOf(projects []model.Project) []string {
	seen := make(map[string]bool)
	var out []string
	for _, project := range projects {
		path := strings.TrimSpace(project.Path)
		if path == "" {
			continue
		}
		path = absClean(path)
		if seen[path] {
			continue
		}
		seen[path] = true
		out = append(out, path)
	}
	return out
}

func aclPathsOf(projectPaths []string, plan *worktree.UninstallPlan) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(path string) {
		if strings.TrimSpace(path) == "" {
			return
		}
		key := absClean(path)
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, key)
	}
	for _, path := range projectPaths {
		add(path)
	}
	if plan != nil {
		for _, repo := range plan.Repos {
			for _, wt := range repo.Worktrees {
				add(wt.Path)
			}
		}
	}
	return out
}

// agentHomeViews are the paths where a mounted bindfs view of the agent user's
// home must never be crossed or deleted through.
func agentHomeViews(cfg config.Config) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(path string) {
		path = strings.TrimSpace(path)
		if path == "" {
			return
		}
		path = absClean(path)
		if seen[path] {
			return
		}
		seen[path] = true
		out = append(out, path)
	}
	if cfg.Storage.DataDir != "" {
		add(filepath.Join(cfg.Storage.DataDir, "agent-home"))
	}
	add(cfg.AgentUser.HomeView)
	return out
}

// targetCollector adds existing paths once, in inventory order.
type targetCollector struct {
	targets []uninstallTarget
	seen    map[string]bool
}

func (tc *targetCollector) add(path, label string, dir bool) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	path = absClean(path)
	if tc.seen == nil {
		tc.seen = make(map[string]bool)
	}
	if tc.seen[path] {
		return nil
	}
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect %s %s: %w", label, path, err)
	}
	if !dir && info.IsDir() {
		return fmt.Errorf("%s %s is a directory", label, path)
	}
	tc.seen[path] = true
	tc.targets = append(tc.targets, uninstallTarget{Path: path, Label: label, Dir: dir})
	return nil
}

// planRuntimeTargets lists the logs, sockets, locks, caches and staging files
// Delta Agent removes even with --keep-data.
func (c uninstallCLI) planRuntimeTargets(cfg config.Config) ([]uninstallTarget, error) {
	var tc targetCollector
	dataDir := cfg.Storage.DataDir
	hostSocket := cfg.Runtime.HostSocket
	files := []struct {
		path  string
		label string
	}{
		{cfg.Pricing.CachePath, "pricing cache"},
		{filepath.Join(dataDir, "server.log"), "server log"},
		{filepath.Join(dataDir, "host.log"), "terminal host log"},
	}
	for _, f := range files {
		if err := tc.add(f.path, f.label, false); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(hostSocket) != "" {
		for _, f := range []struct {
			path  string
			label string
		}{
			{hostSocket, "terminal host socket"},
			{hostSocket + ".lock", "terminal host lock"},
			{hostSocket + ".server.lock", "terminal host server lock"},
		} {
			if err := tc.add(f.path, f.label, false); err != nil {
				return nil, err
			}
		}
	}
	for _, d := range []struct {
		path  string
		label string
	}{
		{filepath.Join(dataDir, "sign-in"), "minted sign-ins"},
		{filepath.Join(dataDir, "runner-staging"), "runner staging"},
	} {
		if err := tc.add(d.path, d.label, true); err != nil {
			return nil, err
		}
	}
	if logPath, err := herdr.SessionLogPath(cfg.Herdr.Session); err != nil {
		return nil, fmt.Errorf("resolve herdr log path: %w", err)
	} else if err := tc.add(logPath, "herdr session log", false); err != nil {
		return nil, err
	}
	if lockPath, err := instancelock.HerdrSessionLockPath(cfg.Herdr.Remote, cfg.Herdr.Session); err != nil {
		return nil, fmt.Errorf("resolve herdr lock path: %w", err)
	} else if err := tc.add(lockPath, "herdr session lock", false); err != nil {
		return nil, err
	}
	return tc.targets, nil
}

// planDataTargets lists the database, backups, secrets key, container/ACME
// state and the data directory removed unless --keep-data is given. A custom
// backup directory outside the data directory loses only files named like
// Delta Agent backups, never the directory itself.
func (c uninstallCLI) planDataTargets(cfg config.Config) ([]uninstallTarget, error) {
	var tc targetCollector
	dataDir := cfg.Storage.DataDir

	db := strings.TrimSpace(cfg.Server.DB)
	if db != "" {
		for _, suffix := range []string{"", "-wal", "-shm", "-journal", ".lock", store.CompactOldSuffix} {
			if err := tc.add(db+suffix, "database", false); err != nil {
				return nil, err
			}
		}
	}

	backupDir := cfg.Storage.BackupDir
	if strings.TrimSpace(backupDir) != "" {
		if !pathWithinAbs(dataDir, backupDir) {
			entries, err := os.ReadDir(backupDir)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("list backups in %s: %w", backupDir, err)
			}
			for _, entry := range entries {
				if !entry.Type().IsRegular() || !store.IsBackupFileName(entry.Name()) {
					continue
				}
				if err := tc.add(filepath.Join(backupDir, entry.Name()), "backup", false); err != nil {
					return nil, err
				}
			}
		} else if absClean(backupDir) != absClean(dataDir) {
			if err := tc.add(backupDir, "backups", true); err != nil {
				return nil, err
			}
		}
	}

	if key, err := orchestrator.SecretsKeyPath(cfg); err != nil {
		return nil, fmt.Errorf("locate secrets key: %w", err)
	} else if err := tc.add(key, "secrets key", false); err != nil {
		return nil, err
	}
	if err := tc.add(cfg.Container.Home, "container home", true); err != nil {
		return nil, err
	}
	if cfg.Server.TLS == config.TLSACME && cfg.Server.ACMEDir != "" {
		if err := tc.add(cfg.Server.ACMEDir, "ACME certificates", true); err != nil {
			return nil, err
		}
	}
	if err := tc.add(dataDir, "data directory", true); err != nil {
		return nil, err
	}
	return tc.targets, nil
}

// apply runs the removal steps in order, stopping before data deletion when
// a service, ACL, artifact or repository cleanup fails.
func (c uninstallCLI) apply(ctx context.Context, p *uninstallPlan) error {
	if err := c.removeServices(ctx, p); err != nil {
		return err
	}
	if err := c.stopServer(ctx, p); err != nil {
		return err
	}
	// Read again: the server may have started a host since the inventory.
	if p.hostSocket != "" {
		if err := c.stopTerminalHost(p.hostSocket); err != nil {
			return err
		}
	}
	if err := c.applySystemd(ctx, p); err != nil {
		return err
	}
	protected := mountedProtectedViews(p.protectedViews, c.isMount)
	var skipped []string
	addSkipped := func(paths ...string) {
		for _, path := range paths {
			if path == "" {
				continue
			}
			if !containsString(skipped, path) {
				skipped = append(skipped, path)
			}
		}
	}
	defer func() { p.skipped = skipped }()
	if !p.keepData && p.cfg.AgentUser.Enabled() && len(p.aclPaths) > 0 {
		if err := c.stripAgentAccess(ctx, p.cfg, p.aclPaths); err != nil {
			return fmt.Errorf("strip agent-user ACLs: %w", err)
		}
	}
	for _, dir := range p.artifactDirs {
		s, err := safeRemoveTree(dir, protected, c.isMount)
		addSkipped(s...)
		if err != nil {
			return fmt.Errorf("remove project artifacts %s: %w", dir, err)
		}
	}
	if !p.keepData && p.worktrees != nil && !p.worktrees.Empty() {
		if err := c.applyWorktrees(ctx, p.worktrees); err != nil {
			return fmt.Errorf("repository cleanup: %w", err)
		}
	}
	targets := append([]uninstallTarget{}, p.runtimeTargets...)
	targets = append(targets, p.dataTargets...)
	seenTarget := make(map[string]bool)
	for _, t := range targets {
		key := absClean(t.Path)
		if seenTarget[key] {
			continue
		}
		seenTarget[key] = true
		var (
			s   []string
			err error
		)
		if t.Dir {
			// The data directory root is exempt from the separate-filesystem
			// skip: it may be a mounted disk whose contents belong to Delta Agent
			// (its contents are removed and the mount root stays). Any other
			// directory target that is a mount point is left alone.
			allowRootMount := !p.keepData && key == absClean(p.cfg.Storage.DataDir)
			s, err = safeRemoveTreeRoot(t.Path, protected, c.isMount, allowRootMount)
		} else {
			s, err = safeRemoveFile(t.Path, protected, c.isMount)
		}
		addSkipped(s...)
		if err != nil {
			return fmt.Errorf("remove %s %s: %w", t.Label, t.Path, err)
		}
	}
	if err := c.removeConfig(p, protected, addSkipped); err != nil {
		return err
	}
	return nil
}

func (c uninstallCLI) removeServices(ctx context.Context, p *uninstallPlan) error {
	if len(p.services) == 0 || c.mgr == nil {
		return nil
	}
	usable := true
	if err := c.mgr.Usable(ctx); err != nil {
		usable = false
		fmt.Fprintf(c.errOut, "uninstall: service manager unavailable: %v; removing Delta Agent's service definitions without stopping them\n", err)
	}
	for _, svc := range p.services {
		if usable {
			if err := c.mgr.Unregister(ctx, svc.Name); err != nil {
				return fmt.Errorf("stop and disable %s: %w", svc.Desc, err)
			}
		}
		if err := os.Remove(svc.File); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove service definition %s: %w", svc.File, err)
		}
		if usable {
			c.mgr.Forget(ctx, svc.Name)
		}
	}
	return nil
}

// stopServer ends the server started outside a service and waits until none
// uses the database, so that nothing writes the files uninstall removes. It
// drains like any stop.
func (c uninstallCLI) stopServer(ctx context.Context, p *uninstallPlan) error {
	running := func() bool { return c.dbLocked(p.cfg) || c.serverPID(ctx, p.cfg) > 0 }
	if !running() {
		return nil
	}
	// The pid of the inventory only while it is still that server's.
	if p.serverPID > 0 && c.serverPID(ctx, p.cfg) == p.serverPID {
		fmt.Fprintf(c.out, "Stopping the server (pid %d)...\n", p.serverPID)
		if err := c.terminate(p.serverPID); err != nil && running() {
			return fmt.Errorf("stop the server (pid %d): %w; stop it yourself, then run uninstall again", p.serverPID, err)
		}
	}
	deadline := c.now().Add(serviceStopTimeout)
	for running() {
		if !c.now().Before(deadline) {
			return fmt.Errorf("a server still uses %s after %s; stop it, then run uninstall again", p.cfg.Server.DB, serviceStopTimeout)
		}
		c.sleep(200 * time.Millisecond)
	}
	return nil
}

func (c uninstallCLI) stopTerminalHost(socket string) error {
	pid := c.hostPID(socket)
	if pid <= 0 {
		return nil
	}
	if err := c.terminate(pid); err != nil {
		if c.hostPID(socket) <= 0 {
			return nil
		}
		return fmt.Errorf("stop terminal host (pid %d): %w", pid, err)
	}
	deadline := c.now().Add(10 * time.Second)
	for c.hostPID(socket) > 0 {
		if !c.now().Before(deadline) {
			return fmt.Errorf("terminal host (pid %d) did not stop within 10s", pid)
		}
		c.sleep(100 * time.Millisecond)
	}
	return nil
}

func (c uninstallCLI) applySystemd(ctx context.Context, p *uninstallPlan) error {
	if !p.scopeListed {
		return nil
	}
	for _, unit := range p.scopes {
		if _, err := c.systemctl(ctx, "stop", unit); err != nil {
			remaining, listErr := c.rawScopes(ctx)
			if listErr != nil || containsString(remaining, unit) {
				return fmt.Errorf("stop systemd scope %s: %w", unit, err)
			}
			// The unit disappeared between listing and stopping: done.
		}
	}
	remaining, err := c.rawScopes(ctx)
	if err != nil {
		fmt.Fprintf(c.errOut, "uninstall: cannot list systemd user scopes: %v; leaving Delta Agent's slices alone\n", err)
		return nil
	}
	slices := []string{"deltaagent-tasks.slice", "deltaagent.slice"}
	busy := make(map[string]bool)
	for _, unit := range remaining {
		out, err := c.systemctl(ctx, "show", "--property=Slice", "--value", "--", unit)
		if err != nil {
			fmt.Fprintf(c.errOut, "uninstall: cannot read the slice of systemd scope %s: %v; leaving Delta Agent's slices alone\n", unit, err)
			return nil
		}
		slice := strings.TrimSpace(out)
		if slice == "" {
			fmt.Fprintf(c.errOut, "uninstall: systemd scope %s reported no slice; leaving Delta Agent's slices alone\n", unit)
			return nil
		}
		for _, candidate := range slices {
			if sliceWithin(slice, candidate) {
				busy[candidate] = true
			}
		}
	}
	for _, slice := range slices {
		if busy[slice] {
			continue
		}
		if _, err := c.systemctl(ctx, "stop", slice); err != nil {
			fmt.Fprintf(c.errOut, "uninstall: stop systemd slice %s: %v\n", slice, err)
		}
	}
	return nil
}

// sliceWithin reports whether a scope sitting in slice is in candidate or a
// sub-slice of it. systemd names a slice's parent by dropping its last
// dash-separated component (deltaagent-tasks.slice is inside deltaagent.slice).
func sliceWithin(slice, candidate string) bool {
	slice = strings.TrimSpace(slice)
	candidate = strings.TrimSpace(candidate)
	if slice == "" || candidate == "" {
		return false
	}
	for {
		if slice == candidate {
			return true
		}
		if !strings.HasSuffix(slice, ".slice") {
			return false
		}
		base := strings.TrimSuffix(slice, ".slice")
		i := strings.LastIndex(base, "-")
		if i <= 0 {
			return false
		}
		slice = base[:i] + ".slice"
	}
}

func (c uninstallCLI) removeConfig(p *uninstallPlan, protected []string, addSkipped func(...string)) error {
	if p.defaultConfig {
		if p.configDirExists {
			s, err := safeRemoveTree(filepath.Dir(p.cfgPath), protected, c.isMount)
			addSkipped(s...)
			if err != nil {
				return fmt.Errorf("remove configuration directory %s: %w", filepath.Dir(p.cfgPath), err)
			}
			return nil
		}
		if p.configFileExists {
			s, err := safeRemoveFile(p.cfgPath, protected, c.isMount)
			addSkipped(s...)
			if err != nil {
				return fmt.Errorf("remove configuration %s: %w", p.cfgPath, err)
			}
		}
		return nil
	}
	if !p.configFileExists {
		return nil
	}
	s, err := safeRemoveFile(p.cfgPath, protected, c.isMount)
	addSkipped(s...)
	if err != nil {
		return fmt.Errorf("remove configuration %s: %w", p.cfgPath, err)
	}
	return nil
}

// --- mount-safe deletion -----------------------------------------------------

// absClean returns path as a clean absolute path when possible.
func absClean(path string) string {
	if path == "" {
		return ""
	}
	path = filepath.Clean(path)
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}

// resolvedPath resolves symlinks where the path or its parent exists.
func resolvedPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	if abs, err := filepath.Abs(path); err == nil {
		if resolved, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
			return filepath.Join(resolved, filepath.Base(abs))
		}
		return abs
	}
	return filepath.Clean(path)
}

// pathWithin reports whether target is base or lies below base.
func pathWithinAbs(base, target string) bool {
	if strings.TrimSpace(base) == "" || strings.TrimSpace(target) == "" {
		return false
	}
	b, t := absClean(base), absClean(target)
	rel, err := filepath.Rel(b, t)
	if err != nil || filepath.IsAbs(rel) {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// underAnyMount reports whether path sits beneath a mounted protected view.
func underAnyMount(path string, protected []string) bool {
	for _, mount := range protected {
		if mount != "" && pathWithinAbs(mount, path) {
			return true
		}
	}
	return false
}

// protectedMountAt returns the mounted protected view that path sits in or
// under (directly or through a symlinked ancestor), or "".
func protectedMountAt(path string, protected []string) string {
	if len(protected) == 0 || path == "" {
		return ""
	}
	for _, candidate := range []string{path, absClean(resolvedPath(path))} {
		for _, mount := range protected {
			if mount != "" && pathWithinAbs(mount, candidate) {
				return mount
			}
		}
	}
	return ""
}

// mountedProtectedViews keeps the candidate views that are mount points now.
func mountedProtectedViews(views []string, isMount func(string) bool) []string {
	seen := make(map[string]bool)
	var out []string
	add := func(path string) {
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		out = append(out, path)
	}
	for _, view := range views {
		view = absClean(view)
		if view == "" || isMount == nil {
			continue
		}
		resolved := absClean(resolvedPath(view))
		if !isMount(view) && (resolved == "" || resolved == view || !isMount(resolved)) {
			continue
		}
		add(view)
		add(resolved)
	}
	return out
}

// safeRemoveFile removes one non-directory path, skipping mount points and
// anything under a mounted protected view.
func safeRemoveFile(path string, protected []string, isMount func(string) bool) ([]string, error) {
	abs := absClean(path)
	if abs == "" {
		return nil, nil
	}
	if mount := protectedMountAt(abs, protected); mount != "" {
		return []string{mount}, nil
	}
	info, err := os.Lstat(abs)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%s is a directory", abs)
	}
	if isMount != nil && isMount(abs) {
		return []string{abs}, nil
	}
	if err := os.Remove(abs); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return nil, nil
}

// safeRemoveTree removes a directory tree without crossing mount points or
// mounted protected agent-home views. The root itself is skipped when it is a
// mount point unless allowRootMount says its contents are Delta Agent's (the
// data directory on its own filesystem): then the contents are removed and the
// mount root stays.
func safeRemoveTree(root string, protected []string, isMount func(string) bool) ([]string, error) {
	return safeRemoveTreeRoot(root, protected, isMount, false)
}

func safeRemoveTreeRoot(root string, protected []string, isMount func(string) bool, allowRootMount bool) ([]string, error) {
	abs := absClean(root)
	if abs == "" {
		return nil, nil
	}
	if mount := protectedMountAt(abs, protected); mount != "" {
		return []string{mount}, nil
	}
	info, err := os.Lstat(abs)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		if isMount != nil && isMount(abs) {
			return []string{abs}, nil
		}
		if err := os.Remove(abs); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		return nil, nil
	}
	rootMount := isMount != nil && isMount(abs)
	if rootMount && !allowRootMount {
		return []string{abs}, nil
	}
	skippedSet := make(map[string]bool)
	var walk func(dir string) (bool, error)
	walk = func(dir string) (bool, error) {
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		hasSkipped := false
		for _, entry := range entries {
			child := filepath.Join(dir, entry.Name())
			if mount := protectedMountAt(child, protected); mount != "" {
				skippedSet[mount] = true
				hasSkipped = true
				continue
			}
			childInfo, err := os.Lstat(child)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return false, err
			}
			if childInfo.IsDir() {
				if isMount != nil && isMount(child) {
					skippedSet[child] = true
					hasSkipped = true
					continue
				}
				childSkipped, err := walk(child)
				if err != nil {
					return false, err
				}
				if childSkipped {
					hasSkipped = true
					continue
				}
				if err := os.Remove(child); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return false, err
				}
				continue
			}
			if isMount != nil && isMount(child) {
				skippedSet[child] = true
				hasSkipped = true
				continue
			}
			if err := os.Remove(child); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return false, err
			}
		}
		return hasSkipped, nil
	}
	hasSkipped, err := walk(abs)
	skipped := sortedKeys(skippedSet)
	if err != nil {
		return skipped, err
	}
	if hasSkipped || rootMount {
		return skipped, nil
	}
	if err := os.Remove(abs); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return skipped, err
	}
	return skipped, nil
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}
