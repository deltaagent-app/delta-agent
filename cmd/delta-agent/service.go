package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/instancelock"
	"deltaagent.app/delta-agent/internal/userauth"
)

// `delta-agent service` makes the server start at login: a systemd user
// service on Linux, a launchd agent on macOS. The service runs `delta-agent
// serve` the way scripts/start.sh does, and stopping it stops the server
// only: the terminal host or herdr keeps every agent running, as it does
// across any restart of the server.

const serviceUsage = `Usage:
  delta-agent service install [--config PATH] [--name NAME] [--boot] [--replace] [--no-start] [--keep-env]
  delta-agent service status  [--json] [--quiet]
  delta-agent service start   [--replace]
  delta-agent service stop
  delta-agent service restart [--replace]
  delta-agent service logs    [-f] [-n LINES]
  delta-agent service uninstall

  install    write the service, make it start at login and start it now: a
             systemd user service on Linux, a launchd agent on macOS. Run it
             again after changing PATH or moving the binary.
  status     installed or not, running or not, and what it runs. Exit status
             0: running, 3: installed but not running, 4: not installed
  start      start the server through the service
  stop       stop the server; it starts again at the next login. Agents keep
             running: the terminal host or herdr holds them
  restart    stop, then start (a new binary or config.toml takes effect)
  logs       the server's log (-f follows it)
  uninstall  stop the server and remove the service

  --config PATH  the config.toml the service serves (install); for the other
                 commands, the service that serves it
  --name NAME    the service's name (default delta-agent: delta-agent.service, or
                 the launchd label local.delta-agent), for a second instance
  --boot         Linux: also start at boot, before anyone logs in
                 (loginctl enable-linger)
  --replace      a server already running outside the service is stopped
                 first, so the service can take over
  --no-start     install only; the service starts at the next login
  --keep-env     keep the PATH, locale and XDG folders an installed service
                 has, instead of taking this shell's
`

// defaultServiceName is the service's name unless --name says otherwise.
const defaultServiceName = "delta-agent"

// Exit statuses of `delta-agent service status`, after LSB's for init scripts.
const (
	serviceExitStopped      = 3
	serviceExitNotInstalled = 4
)

// serviceUpWait is how long start waits for the server to answer.
const serviceUpWait = 30 * time.Second

// serviceCLI is what the service commands need from their surroundings, so
// tests can stand in a service manager, a server and a clock.
type serviceCLI struct {
	out, errOut io.Writer
	getenv      func(string) string
	// mgr is nil on a system without a supported service manager.
	mgr        serviceManager
	goos       string
	loadConfig func(string) (config.Config, error)
	// configPath is config.toml's default path.
	configPath func() (string, error)
	binary     func() (string, error)
	home       func() (string, error)
	// probe asks what answers on addr for Delta Agent's health: the database
	// it serves and its pid, or "" and 0.
	probe func(ctx context.Context, addr string) (db string, pid int)
	// dbLocked reports whether a server holds cfg's database; holder is
	// the pid that server wrote into the lock, or 0.
	dbLocked  func(cfg config.Config) bool
	holder    func(cfg config.Config) int
	terminate func(pid int) error
	sleep     func(time.Duration)
	now       func() time.Time
	// show runs a command attached to this terminal (the log's tail).
	show func(argv []string) error
	// openLink opens a sign-in link in the person's browser and reports
	// whether it did.
	openLink func(ctx context.Context, link string) bool
}

func defaultServiceCLI() serviceCLI {
	return serviceCLI{
		out:        os.Stdout,
		errOut:     os.Stderr,
		getenv:     os.Getenv,
		mgr:        newServiceManager(hostOS, os.Getenv, execService),
		goos:       hostOS,
		loadConfig: config.Load,
		configPath: config.DefaultPath,
		binary:     func() (string, error) { return serviceBinary(os.Args[0], exec.LookPath) },
		home:       os.UserHomeDir,
		probe:      platformHealth,
		dbLocked:   databaseLocked,
		holder:     databaseLockHolder,
		terminate:  terminate,
		sleep:      time.Sleep,
		now:        time.Now,
		show:       showCommand,
		openLink: func(ctx context.Context, link string) bool {
			argv := thisDesktop(ctx).opener(link)
			return argv != nil && startOpener(argv) == nil
		},
	}
}

func runService(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, serviceUsage)
		os.Exit(2)
	}
	os.Exit(defaultServiceCLI().main(context.Background(), args))
}

// serviceFlags are every service command's flags; each command reads the
// ones it documents.
type serviceFlags struct {
	action                 string
	config, name           string
	boot, replace, noStart bool
	keepEnv                bool
	json, quiet, follow    bool
	lines                  int
	// nameGiven and configGiven: the flag was on the command line.
	nameGiven, configGiven bool
}

func (c serviceCLI) parse(args []string) (serviceFlags, error) {
	f := serviceFlags{action: args[0], name: defaultServiceName, lines: 50}
	fs := flag.NewFlagSet("service "+f.action, flag.ContinueOnError)
	fs.SetOutput(c.errOut)
	fs.Usage = func() { fmt.Fprint(c.errOut, serviceUsage) }
	fs.StringVar(&f.config, "config", "", "configuration file")
	fs.StringVar(&f.name, "name", defaultServiceName, "service name")
	switch f.action {
	case "install":
		fs.BoolVar(&f.boot, "boot", false, "also start at boot (Linux)")
		fs.BoolVar(&f.replace, "replace", false, "stop a server running outside the service first")
		fs.BoolVar(&f.noStart, "no-start", false, "install only")
		fs.BoolVar(&f.keepEnv, "keep-env", false, "keep the installed service's environment")
	case "start", "restart":
		fs.BoolVar(&f.replace, "replace", false, "stop a server running outside the service first")
	case "status":
		fs.BoolVar(&f.json, "json", false, "print JSON")
		fs.BoolVar(&f.quiet, "quiet", false, "print nothing; the exit status says")
	case "logs":
		fs.BoolVar(&f.follow, "f", false, "follow the log")
		fs.BoolVar(&f.follow, "follow", false, "follow the log")
		fs.IntVar(&f.lines, "n", 50, "lines to show")
	case "stop", "uninstall":
	default:
		return f, fmt.Errorf("unknown service command %q", f.action)
	}
	if err := fs.Parse(args[1:]); err != nil {
		return f, err
	}
	if fs.NArg() > 0 {
		return f, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	fs.Visit(func(fl *flag.Flag) {
		switch fl.Name {
		case "name":
			f.nameGiven = true
		case "config":
			f.configGiven = true
		}
	})
	if err := checkServiceName(f.name); err != nil {
		return f, err
	}
	if f.config != "" {
		abs, err := filepath.Abs(config.Expand(f.config))
		if err != nil {
			return f, err
		}
		f.config = abs
	}
	return f, nil
}

func (c serviceCLI) main(ctx context.Context, args []string) int {
	switch args[0] {
	case "help", "-h", "--help":
		fmt.Fprint(c.out, serviceUsage)
		return 0
	}
	f, err := c.parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintf(c.errOut, "service: %v\n", err)
		return 2
	}
	if c.mgr == nil {
		fmt.Fprintf(c.errOut, "service: Delta Agent installs a login service on Linux (systemd) and macOS (launchd), not on %s\n", c.goos)
		return 1
	}
	switch f.action {
	case "install":
		return c.install(ctx, f)
	case "status":
		return c.status(ctx, f)
	case "logs":
		return c.logs(ctx, f)
	}
	info, err := c.find(f)
	if err != nil {
		fmt.Fprintf(c.errOut, "service: %v\n", err)
		return 1
	}
	switch f.action {
	case "start":
		return c.start(ctx, f, info)
	case "stop":
		return c.stop(ctx, info)
	case "restart":
		return c.restart(ctx, f, info)
	case "uninstall":
		return c.uninstall(ctx, info)
	}
	return 2
}

// serviceInfo is one login service as its definition and manager tell it.
type serviceInfo struct {
	Name      string
	File      string
	Installed bool
	Def       serviceDef
	State     serviceState
	// Wanted is what the command was asked for when nothing is installed:
	// a name, or the config.toml no service serves.
	Wanted string
}

// find resolves the service a command is about: --name, else the one that
// serves --config, else the default name.
func (c serviceCLI) find(f serviceFlags) (serviceInfo, error) {
	if !f.nameGiven && !f.configGiven {
		path, err := c.configPath()
		if err != nil {
			return serviceInfo{}, err
		}
		info, err := c.findByConfig(path)
		if err != nil || info.Installed {
			return info, err
		}
	}
	if !f.nameGiven && f.configGiven {
		info, err := c.findByConfig(f.config)
		if err != nil || info.Installed {
			return info, err
		}
		return serviceInfo{Wanted: f.config}, nil
	}
	return c.read(f.name)
}

// read loads the definition of service name, if one is installed.
func (c serviceCLI) read(name string) (serviceInfo, error) {
	info := serviceInfo{Name: name, File: c.mgr.File(name), Wanted: name}
	data, err := os.ReadFile(info.File)
	if errors.Is(err, fs.ErrNotExist) {
		return info, nil
	}
	if err != nil {
		return info, err
	}
	def, ok := c.mgr.Parse(data)
	if !ok {
		return info, fmt.Errorf("%s was not written by delta-agent service install; it is left alone (choose another --name)", info.File)
	}
	def.Name = name
	info.Def, info.Installed = def, true
	return info, nil
}

// findByConfig finds the installed service whose definition serves
// configPath.
func (c serviceCLI) findByConfig(configPath string) (serviceInfo, error) {
	return c.findInstallation(configPath, "")
}

// Compare database paths too. Two config files can share one database,
// including when one of the files is a link or an offline copy.
func (c serviceCLI) findInstallation(configPath, db string) (serviceInfo, error) {
	var match serviceInfo
	entries, err := os.ReadDir(c.mgr.Dir())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return serviceInfo{}, err
	}
	for _, e := range entries {
		name := c.mgr.NameOf(e.Name())
		if name == "" || checkServiceName(name) != nil {
			continue
		}
		info, err := c.read(name)
		if err != nil || !info.Installed {
			continue
		}
		if sameFile(info.Def.Config, configPath) {
			if match.Installed {
				return serviceInfo{}, errors.New("multiple login services for this configuration. Select --name to uninstall the duplicate")
			}
			match = info
			continue
		}
		if db != "" {
			if _, err := os.Stat(info.Def.Config); errors.Is(err, os.ErrNotExist) {
				continue
			}
			other, err := config.LoadReadOnly(info.Def.Config)
			if err != nil {
				return serviceInfo{}, fmt.Errorf("cannot verify service %s database: %w", name, err)
			}
			if sameFile(other.Server.DB, db) {
				return serviceInfo{}, fmt.Errorf("%s already serves this database. Update or uninstall that service first", name)
			}
		}
	}
	return match, nil
}

// withState asks the manager about info's service.
func (c serviceCLI) withState(ctx context.Context, info serviceInfo) (serviceInfo, error) {
	if info.Name == "" {
		return info, nil
	}
	st, err := c.mgr.State(ctx, info.Name)
	info.State = st
	return info, err
}

// describe names the service for a person: "systemd user service
// delta-agent.service".
func (c serviceCLI) describe(name string) string {
	if c.mgr.Kind() == "launchd" {
		return "launchd agent " + c.mgr.Unit(name)
	}
	return "systemd user service " + c.mgr.Unit(name)
}

func (c serviceCLI) printf(format string, args ...any) { fmt.Fprintf(c.out, format, args...) }
func (c serviceCLI) fail(format string, args ...any) int {
	fmt.Fprintf(c.errOut, "service: "+format+"\n", args...)
	return 1
}

// --- install -------------------------------------------------------------------

func (c serviceCLI) install(ctx context.Context, f serviceFlags) int {
	if err := c.mgr.Usable(ctx); err != nil {
		return c.fail("%v", err)
	}
	if f.boot {
		if _, ok := c.mgr.(bootStarter); !ok {
			return c.fail("--boot: a launchd agent starts when you log in to this Mac; macOS has no user service that starts before")
		}
	}
	cfgPath := f.config
	if cfgPath == "" {
		p, err := c.configPath()
		if err != nil {
			return c.fail("%v", err)
		}
		cfgPath = p
	}
	cfg, err := c.loadConfig(cfgPath)
	if err != nil {
		return c.fail("load %s: %v", cfgPath, err)
	}
	bin, err := c.binary()
	if err != nil {
		return c.fail("%v", err)
	}
	home, err := c.home()
	if err != nil {
		return c.fail("%v", err)
	}

	// One service per configuration: two would fight over its database.
	if other, err := c.findInstallation(cfgPath, cfg.Server.DB); err != nil {
		return c.fail("%v", err)
	} else if other.Installed && other.Name != f.name {
		return c.fail("the %s already serves %s; `delta-agent service install --name %s` updates it",
			c.describe(other.Name), cfgPath, other.Name)
	}
	info, err := c.read(f.name)
	if err != nil {
		return c.fail("%v", err)
	}
	if info.Installed && !sameFile(info.Def.Config, cfgPath) && !f.nameGiven {
		return c.fail("the %s serves %s; pass --name to install a second service for %s",
			c.describe(f.name), info.Def.Config, cfgPath)
	}

	def := serviceDef{
		Name: f.name, Binary: bin, Config: cfgPath, Home: home,
		Env: serviceEnvironment(c.getenv),
	}
	if f.keepEnv && info.Installed {
		def.Env = info.Def.Env
	}
	if c.mgr.AppendsLog(ctx) {
		def.Log = filepath.Join(cfg.Storage.DataDir, "server.log")
	}
	if err := checkDefValues(def); err != nil {
		return c.fail("%v", err)
	}
	// The server's own folders, owner-only, before anything appends its log.
	if err := cfg.EnsureDirs(); err != nil {
		return c.fail("create the data directory: %v", err)
	}
	content := c.mgr.Render(def)
	old, _ := os.ReadFile(info.File)
	changed := !bytes.Equal(old, content)
	if changed {
		if err := writeServiceFile(info.File, content); err != nil {
			return c.fail("%v", err)
		}
	}
	if err := c.mgr.Register(ctx, f.name); err != nil {
		return c.fail("%v", err)
	}
	switch {
	case !info.Installed:
		c.printf("Installed the %s: Delta Agent starts at login.\n  file    %s\n", c.describe(f.name), info.File)
	case changed:
		c.printf("Updated the %s.\n  file    %s\n", c.describe(f.name), info.File)
	default:
		c.printf("The %s is installed and up to date.\n", c.describe(f.name))
	}
	c.printf("  binary  %s\n  config  %s\n", def.Binary, def.Config)
	if def.Log != "" {
		c.printf("  log     %s\n", def.Log)
	}
	if f.boot {
		c.enableBoot(ctx)
	}

	if f.noStart {
		c.printf("It starts at the next login; `delta-agent service start` starts it now.\n")
		return 0
	}
	info.Def, info.Installed = def, true
	info, err = c.withState(ctx, info)
	if err != nil {
		return c.fail("%v", err)
	}
	if info.State.Running {
		if !changed {
			c.printf("It runs (pid %d) at %s.\n", info.State.PID, signInBase(cfg))
			return 0
		}
		c.printf("Restarting it to apply the change; agents keep running...\n")
		from := logSize(info.Def)
		if err := c.mgr.Restart(ctx, f.name); err != nil {
			return c.fail("%v", err)
		}
		return c.waitUp(ctx, info, cfg, from)
	}
	return c.startStopped(ctx, f, info, cfg)
}

// writeServiceFile writes a definition whole: a manager reading it halfway
// would load half a unit.
func writeServiceFile(path string, content []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(content); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// enableBoot turns on systemd's linger for this account, or says how to.
func (c serviceCLI) enableBoot(ctx context.Context) {
	b := c.mgr.(bootStarter)
	if b.StartsAtBoot() {
		c.printf("It starts at boot too: this account lingers.\n")
		return
	}
	if err := b.EnableBoot(ctx); err != nil {
		fmt.Fprintf(c.errOut, "service: starting at boot needs linger, which was refused: %v\n  run: %s\n", err, b.BootCommand())
		return
	}
	c.printf("It starts at boot too, before anyone logs in (linger is on for this account).\n")
}

// --- start, stop, restart ------------------------------------------------------

func (c serviceCLI) notInstalled(info serviceInfo) int {
	if info.Name == "" {
		fmt.Fprintf(c.errOut, "service: no login service serves %s; `delta-agent service install --config %s` installs one\n",
			info.Wanted, shellArg(info.Wanted))
	} else {
		fmt.Fprintf(c.errOut, "service: the %s is not installed; `delta-agent service install` installs it\n", c.describe(info.Name))
	}
	return serviceExitNotInstalled
}

// serviceConfig loads the config.toml a service serves.
func (c serviceCLI) serviceConfig(info serviceInfo) (config.Config, error) {
	return c.loadConfig(info.Def.Config)
}

func (c serviceCLI) start(ctx context.Context, f serviceFlags, info serviceInfo) int {
	if !info.Installed {
		return c.notInstalled(info)
	}
	if err := c.mgr.Usable(ctx); err != nil {
		return c.fail("%v", err)
	}
	cfg, err := c.serviceConfig(info)
	if err != nil {
		return c.fail("load %s: %v", info.Def.Config, err)
	}
	info, err = c.withState(ctx, info)
	if err != nil {
		return c.fail("%v", err)
	}
	if info.State.Running {
		c.printf("The %s already runs (pid %d) at %s.\n", c.describe(info.Name), info.State.PID, signInBase(cfg))
		return 0
	}
	return c.startStopped(ctx, f, info, cfg)
}

// startStopped starts a service that does not run. A server already running
// outside it holds the database, so the service could not start: --replace
// stops that server first; without it the service is left to the next
// login.
func (c serviceCLI) startStopped(ctx context.Context, f serviceFlags, info serviceInfo, cfg config.Config) int {
	if c.dbLocked(cfg) {
		if !f.replace {
			pid := c.outsidePID(ctx, cfg)
			who := "A Delta Agent server"
			if pid > 0 {
				who = fmt.Sprintf("A Delta Agent server (pid %d)", pid)
			}
			c.printf("%s already runs outside the service, on the same database, so the service was not started.\n"+
				"`delta-agent service start --replace` stops that server and starts the service; agents keep running.\n", who)
			return 0
		}
		if err := c.stopOutside(ctx, cfg); err != nil {
			return c.fail("%v", err)
		}
	}
	from := logSize(info.Def)
	if err := c.mgr.Start(ctx, info.Name); err != nil {
		return c.fail("%v", err)
	}
	return c.waitUp(ctx, info, cfg, from)
}

// outsidePID is the pid of the server that holds cfg's database: the one
// that answers on cfg's address for it, else the pid written into the lock
// (a server still migrating does not answer yet), or 0.
func (c serviceCLI) outsidePID(ctx context.Context, cfg config.Config) int {
	if db, pid := c.probe(ctx, cfg.Server.Addr); db != "" && pid > 0 && sameFile(db, cfg.Server.DB) {
		return pid
	}
	return c.holder(cfg)
}

// stopOutside ends a server running outside the service on cfg's database
// and waits until it has let the database go. It drains like any stop.
func (c serviceCLI) stopOutside(ctx context.Context, cfg config.Config) error {
	pid := c.outsidePID(ctx, cfg)
	if pid <= 0 {
		return fmt.Errorf("a Delta Agent server holds %s, but its pid is not known; stop it, then run `delta-agent service start`",
			cfg.Server.DB)
	}
	c.printf("Stopping the server running outside the service (pid %d); agents keep running...\n", pid)
	if err := c.terminate(pid); err != nil {
		return fmt.Errorf("stop pid %d: %w", pid, err)
	}
	start := c.now()
	next := 5 * time.Second
	for c.dbLocked(cfg) {
		waited := c.now().Sub(start)
		if waited >= serviceStopTimeout {
			return fmt.Errorf("the server (pid %d) still holds the database after %s; it may be finishing a start: try again", pid, serviceStopTimeout)
		}
		if waited >= next {
			c.printf("  still shutting down after %ds: starts in flight (a git worktree create) finish first\n", int(waited.Seconds()))
			next += 15 * time.Second
		}
		c.sleep(200 * time.Millisecond)
	}
	return nil
}

// waitUp waits for the started service to answer for its database. from is
// where the service's log ended before the start (logSize).
func (c serviceCLI) waitUp(ctx context.Context, info serviceInfo, cfg config.Config, from int64) int {
	start := c.now()
	url := signInBase(cfg)
	for {
		st, err := c.mgr.State(ctx, info.Name)
		if err != nil {
			return c.fail("%v", err)
		}
		// Something else on the port may take the connection and never
		// answer: one probe must not hold the wait.
		pctx, cancel := context.WithTimeout(ctx, time.Second)
		db, pid := c.probe(pctx, cfg.Server.Addr)
		cancel()
		if db != "" && sameFile(db, cfg.Server.DB) {
			if st.PID > 0 {
				pid = st.PID
			}
			c.printf("Delta Agent runs at %s (pid %d).\n", url, pid)
			if link := c.printSignInLink(info.Def, from); link != "" && cfg.Server.PublicURL == "" && c.openLink(ctx, link) {
				c.printf("%s", openedNote)
			}
			return 0
		}
		waited := c.now().Sub(start)
		if st.Failed || st.Restarting || !st.Running && waited >= 3*time.Second {
			fmt.Fprintf(c.errOut, "service: the server did not start%s\n", detailText(st.Detail))
			c.tailLog(info.Def, 15)
			return 1
		}
		if waited >= serviceUpWait {
			c.printf("The server runs (pid %d) but does not answer at %s yet; a database migration may still run.\n"+
				"`delta-agent service logs -f` shows it.\n", st.PID, url)
			return 0
		}
		c.sleep(250 * time.Millisecond)
	}
}

// signInLinkRE finds the one-time link a server's first start writes to its
// output (announceSignIn); scripts/server.sh looks for the same.
var signInLinkRE = regexp.MustCompile(`https?://[^\s"]+/#token=` + regexp.QuoteMeta(userauth.SignInCodePrefix) + `[A-Za-z0-9_-]+`)

// logSize is how far the service's log reaches before a start, so that a
// link the start writes is told from an older one; -1 without a log file.
func logSize(def serviceDef) int64 {
	if def.Log == "" {
		return -1
	}
	fi, err := os.Stat(def.Log)
	if err != nil {
		return 0
	}
	return fi.Size()
}

// printSignInLink repeats the one-time sign-in link the server wrote to its
// log after offset from. The first start makes the operator token and prints
// that link, and a service has no terminal to print it on. The link is worth
// nothing once used; the journal (systemd before 240) is not read. It returns
// the link, "" without one.
func (c serviceCLI) printSignInLink(def serviceDef, from int64) string {
	if from < 0 {
		return ""
	}
	f, err := os.Open(def.Log)
	if err != nil {
		return ""
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || fi.Size() < from {
		from = 0 // the log was rotated or cut meanwhile
	}
	if _, err := f.Seek(from, io.SeekStart); err != nil {
		return ""
	}
	data, err := io.ReadAll(io.LimitReader(f, 1<<20))
	if err != nil {
		return ""
	}
	links := signInLinkRE.FindAll(data, -1)
	if len(links) == 0 {
		return ""
	}
	link := string(links[len(links)-1])
	c.printf("\nDelta Agent asks for a sign-in. Open this link once to sign your browser in:\n  %s\n"+
		"`delta-agent token url` prints another.\n", link)
	return link
}

func detailText(d string) string {
	if d == "" {
		return ""
	}
	return " (" + d + ")"
}

// tailLog prints the end of the service's log to errOut.
func (c serviceCLI) tailLog(def serviceDef, lines int) {
	if def.Log == "" {
		fmt.Fprintf(c.errOut, "  `delta-agent service logs` shows why\n")
		return
	}
	data, err := os.ReadFile(def.Log)
	if err != nil {
		return
	}
	all := strings.Split(strings.TrimRight(string(data), "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	fmt.Fprintf(c.errOut, "  the end of %s:\n", def.Log)
	for _, l := range all {
		fmt.Fprintf(c.errOut, "  %s\n", l)
	}
}

func (c serviceCLI) stop(ctx context.Context, info serviceInfo) int {
	if !info.Installed {
		return c.notInstalled(info)
	}
	info, err := c.withState(ctx, info)
	if err != nil {
		return c.fail("%v", err)
	}
	if !info.State.Running && !info.State.Restarting {
		c.printf("The %s does not run.\n", c.describe(info.Name))
		return 0
	}
	c.printf("Stopping the server (pid %d); agents keep running...\n", info.State.PID)
	if err := c.mgr.Stop(ctx, info.Name); err != nil {
		return c.fail("%v", err)
	}
	c.printf("Stopped. It starts again at the next login; `delta-agent service start` starts it now.\n")
	return 0
}

func (c serviceCLI) restart(ctx context.Context, f serviceFlags, info serviceInfo) int {
	if !info.Installed {
		return c.notInstalled(info)
	}
	info, err := c.withState(ctx, info)
	if err != nil {
		return c.fail("%v", err)
	}
	cfg, err := c.serviceConfig(info)
	if err != nil {
		return c.fail("load %s: %v", info.Def.Config, err)
	}
	if !info.State.Running {
		return c.startStopped(ctx, f, info, cfg)
	}
	c.printf("Restarting the server (pid %d); agents keep running...\n", info.State.PID)
	from := logSize(info.Def)
	if err := c.mgr.Restart(ctx, info.Name); err != nil {
		return c.fail("%v", err)
	}
	return c.waitUp(ctx, info, cfg, from)
}

func (c serviceCLI) uninstall(ctx context.Context, info serviceInfo) int {
	if !info.Installed {
		if info.Name == "" {
			c.printf("No login service serves %s.\n", info.Wanted)
		} else {
			c.printf("The %s is not installed.\n", c.describe(info.Name))
		}
		return 0
	}
	info, _ = c.withState(ctx, info)
	if info.State.Running {
		c.printf("Stopping the server (pid %d); agents keep running...\n", info.State.PID)
	}
	if err := c.mgr.Unregister(ctx, info.Name); err != nil && info.State.Loaded {
		return c.fail("%v", err)
	}
	if err := os.Remove(info.File); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return c.fail("%v", err)
	}
	c.mgr.Forget(ctx, info.Name)
	c.printf("Removed the %s: Delta Agent no longer starts at login.\n", c.describe(info.Name))
	if info.State.Running {
		c.printf("The server stopped; `delta-agent serve` runs it in a terminal.\n")
	}
	if b, ok := c.mgr.(bootStarter); ok && b.StartsAtBoot() {
		c.printf("This account still lingers (its user services start at boot); `loginctl disable-linger` ends that.\n")
	}
	return 0
}

// --- status and logs ---------------------------------------------------------

// serviceStatusJSON is `delta-agent service status --json`.
type serviceStatusJSON struct {
	Name      string `json:"name,omitempty"`
	Manager   string `json:"manager"`
	Unit      string `json:"unit,omitempty"`
	File      string `json:"file,omitempty"`
	Installed bool   `json:"installed"`
	Enabled   bool   `json:"enabled"`
	Running   bool   `json:"running"`
	PID       int    `json:"pid,omitempty"`
	Failed    bool   `json:"failed"`
	Detail    string `json:"detail,omitempty"`
	Binary    string `json:"binary,omitempty"`
	// BinaryMissing: the binary the service runs is gone.
	BinaryMissing bool   `json:"binary_missing,omitempty"`
	Config        string `json:"config,omitempty"`
	Log           string `json:"log,omitempty"`
	Boot          bool   `json:"boot"`
}

func (c serviceCLI) status(ctx context.Context, f serviceFlags) int {
	info, err := c.find(f)
	if err != nil {
		return c.fail("%v", err)
	}
	if info.Installed {
		if err := c.mgr.Usable(ctx); err != nil {
			return c.fail("%v", err)
		}
		if info, err = c.withState(ctx, info); err != nil {
			return c.fail("%v", err)
		}
	}
	code := 0
	switch {
	case !info.Installed:
		code = serviceExitNotInstalled
	case !info.State.Running:
		code = serviceExitStopped
	}
	if f.quiet {
		return code
	}
	s := serviceStatusJSON{
		Name: info.Name, Manager: c.mgr.Kind(), File: info.File, Installed: info.Installed,
	}
	if info.Name != "" {
		s.Unit = c.mgr.Unit(info.Name)
	}
	if info.Installed {
		d, st := info.Def, info.State
		s.Enabled, s.Running, s.PID, s.Failed, s.Detail = st.Enabled, st.Running, st.PID, st.Failed || st.Restarting, st.Detail
		s.Binary, s.Config, s.Log = d.Binary, d.Config, d.Log
		_, err := os.Stat(d.Binary)
		s.BinaryMissing = errors.Is(err, fs.ErrNotExist)
	}
	if b, ok := c.mgr.(bootStarter); ok {
		s.Boot = b.StartsAtBoot()
	}
	if f.json {
		enc := json.NewEncoder(c.out)
		enc.SetIndent("", "  ")
		_ = enc.Encode(s)
		return code
	}
	switch {
	case !info.Installed && info.Name == "":
		c.printf("login service: none serves %s\n  `delta-agent service install --config %s` installs one\n", info.Wanted, shellArg(info.Wanted))
		return code
	case !info.Installed:
		c.printf("login service: not installed\n  `delta-agent service install` makes Delta Agent start at login\n")
		return code
	case s.Running:
		c.printf("login service: running (pid %d)\n", s.PID)
	case s.Failed:
		c.printf("login service: failed%s\n", detailText(s.Detail))
	default:
		c.printf("login service: stopped\n")
	}
	c.printf("  service  %s\n  file     %s\n", c.describe(info.Name), info.File)
	starts := "not at login: disabled (`delta-agent service install` enables it)"
	if s.Enabled {
		starts = "at login"
		if s.Boot {
			starts += ", and at boot (this account lingers)"
		}
	}
	c.printf("  starts   %s\n", starts)
	missing := ""
	if s.BinaryMissing {
		missing = " (missing: install the service again from the binary you use now)"
	}
	c.printf("  binary   %s%s\n  config   %s\n", s.Binary, missing, s.Config)
	if s.Log != "" {
		c.printf("  log      %s\n", s.Log)
	} else if cmd := c.mgr.JournalCommand(info.Name, 50, false); cmd != nil {
		c.printf("  log      the journal: %s\n", strings.Join(cmd, " "))
	}
	if cfg, err := c.serviceConfig(info); err == nil {
		c.printf("  url      %s\n", signInBase(cfg))
	}
	return code
}

func (c serviceCLI) logs(ctx context.Context, f serviceFlags) int {
	info, err := c.find(f)
	if err != nil {
		return c.fail("%v", err)
	}
	if !info.Installed {
		return c.notInstalled(info)
	}
	if f.lines <= 0 {
		f.lines = 50
	}
	argv := c.mgr.JournalCommand(info.Name, f.lines, f.follow)
	if info.Def.Log != "" {
		if _, err := os.Stat(info.Def.Log); err != nil {
			c.printf("No log yet at %s.\n", info.Def.Log)
			if !f.follow {
				return 0
			}
		}
		argv = []string{"tail", "-n", strconv.Itoa(f.lines), info.Def.Log}
		if f.follow {
			argv = []string{"tail", "-n", strconv.Itoa(f.lines), "-F", info.Def.Log}
		}
	}
	if argv == nil {
		return c.fail("the %s has no log file", c.describe(info.Name))
	}
	if err := c.show(argv); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode()
		}
		return c.fail("%v", err)
	}
	return 0
}

// showCommand runs argv on this terminal. Ctrl-C ends it, not this process
// first, so a followed log ends quietly.
func showCommand(argv []string) error {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	signal.Ignore(os.Interrupt)
	defer signal.Reset(os.Interrupt)
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) && !exit.Exited() {
		return nil
	}
	return err
}

// databaseLockHolder is the pid the server holding cfg's database lock wrote into
// it, while that process lives, or 0.
func databaseLockHolder(cfg config.Config) int {
	data, err := os.ReadFile(cfg.Server.DB + ".lock")
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 || pid == os.Getpid() || !processAlive(pid) {
		return 0
	}
	return pid
}

// databaseLocked reports whether a server holds cfg's database lock. Taking
// it for a moment is the test; a database the lock cannot be taken on for
// another reason counts as free.
func databaseLocked(cfg config.Config) bool {
	l, err := instancelock.AcquireDatabase(cfg)
	if err != nil {
		return errors.Is(err, instancelock.ErrLocked)
	}
	l.Release()
	return false
}
