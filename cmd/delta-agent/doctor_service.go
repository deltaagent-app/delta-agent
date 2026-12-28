package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
)

// The login service check: whether Delta Agent starts at login
// (`delta-agent service install`), and whether that service runs. {unit} is the
// service's name as its manager knows it (delta-agent.service, local.delta-agent).
var (
	msgServiceTitle = i18n.Define("server.health.server.service.title", "Login service",
		"Settings › Health: the title of the check whether Delta Agent's server starts by itself when you log in.")
	msgServiceUnusable = i18n.Define("server.health.server.service.unusable",
		"Delta Agent cannot start at login here: no service manager answers",
		"Settings › Health: a check's finding where there is no systemd user manager (or launchd) to start the server. Delta Agent is this product.")
	msgServiceUnusableExplain = i18n.Define("server.health.server.service.unusable.explain",
		"The server runs only while whatever started it keeps it running, and nothing starts it again after a reboot.",
		"Settings › Health: what having no login service means.")
	msgServiceUnusableFix = i18n.Define("server.health.server.service.unusable.fix",
		"Start delta-agent serve from this system's own init, or run Delta Agent's container image (docs/guides/remote.md)",
		"Settings › Health: a fix. delta-agent serve is a command and docs/guides/remote.md a file: keep them.")
	msgServiceNone = i18n.Define("server.health.server.service.none", "Delta Agent does not start at login",
		"Settings › Health: a check's finding. Delta Agent is this product.")
	msgServiceNoneFix = i18n.Define("server.health.server.service.none.fix",
		"Install the login service: it starts the server now and at every login, and stopping it never ends an agent",
		"Settings › Health: a fix; the command is shown beside it.")
	msgServiceRunning = i18n.Define("server.health.server.service.running",
		"Delta Agent starts at login as {unit}, which runs (pid {pid})",
		"Settings › Health: a check's finding. {unit} is a service's name such as delta-agent.service; {pid} a process id.")
	msgServiceRunningOnce = i18n.Define("server.health.server.service.runningNotEnabled",
		"the login service {unit} runs (pid {pid}) but does not start at login",
		"Settings › Health: a check's finding. {unit} is a service's name such as delta-agent.service; {pid} a process id.")
	msgServiceOutside = i18n.Define("server.health.server.service.outside",
		"Delta Agent runs outside its login service {unit}, which starts it at the next login",
		"Settings › Health: a check's finding: the server was started by hand while a login service is installed. {unit} is a service's name such as delta-agent.service.")
	msgServiceOutsideFix = i18n.Define("server.health.server.service.outside.fix",
		"Move the server into the service now; agents keep running",
		"Settings › Health: a fix; the command is shown beside it.")
	msgServiceFailed = i18n.Define("server.health.server.service.failed", "the login service {unit} failed to start",
		"Settings › Health: a check's finding. {unit} is a service's name such as delta-agent.service.")
	msgServiceFailedExplain = i18n.Define("server.health.server.service.failed.explain",
		"Nothing serves Delta Agent until it runs; it is tried again at the next login.",
		"Settings › Health: what a failed login service means. Delta Agent is this product.")
	msgServiceFailedFix = i18n.Define("server.health.server.service.failed.fix",
		"Read its log, then start it again with delta-agent service start",
		"Settings › Health: a fix; the log command is shown beside it. delta-agent service start is a command: keep it.")
	msgServiceStopped = i18n.Define("server.health.server.service.stopped",
		"the login service {unit} is stopped; it starts at the next login",
		"Settings › Health: a check's finding. {unit} is a service's name such as delta-agent.service.")
	msgServiceStartFix = i18n.Define("server.health.server.service.start.fix", "Start it now",
		"Settings › Health: a fix; the command is shown beside it.")
	msgServiceDisabled = i18n.Define("server.health.server.service.disabled",
		"the login service {unit} is installed but does not start at login",
		"Settings › Health: a check's finding. {unit} is a service's name such as delta-agent.service.")
	msgServiceReinstallFix = i18n.Define("server.health.server.service.reinstall.fix",
		"Install it again, from the delta-agent binary you use now",
		"Settings › Health: a fix; the command is shown beside it. delta-agent is the program's name: keep it.")
	msgServiceBinaryMissing = i18n.Define("server.health.server.service.binaryMissing",
		"the login service {unit} runs {binary}, which is not there any more",
		"Settings › Health: a check's finding. {unit} is a service's name such as delta-agent.service; {binary} a file.")
	msgServiceBinaryMissingExplain = i18n.Define("server.health.server.service.binaryMissing.explain",
		"It cannot start the server at login.",
		"Settings › Health: what a login service whose program is gone means.")
	msgServiceOtherBinary = i18n.Define("server.health.server.service.otherBinary",
		"the login service {unit} runs {binary}, not {self}",
		"Settings › Health: a check's finding. {unit} is a service's name such as delta-agent.service; {binary} and {self} are program files.")
	msgServiceOtherBinaryExplain = i18n.Define("server.health.server.service.otherBinary.explain",
		"A new build of the second file never reaches the running server: the service keeps starting the first.",
		"Settings › Health: what a login service that runs another program file means. The finding above names the two files in this order.")
	msgServiceOtherBinaryFix = i18n.Define("server.health.server.service.otherBinary.fix",
		"If the service should run the second file, install it again from there; agents keep running",
		"Settings › Health: a fix; the command is shown beside it.")
	msgServiceBehind = i18n.Define("server.health.server.service.behind",
		"the login service {unit} runs {version}, {count, plural, one {# commit} other {# commits}} behind its checkout {checkout}",
		"Settings › Health: a check's finding, for a server built from source. {unit} is a service's name such as delta-agent.service, {version} the running version, {checkout} the source folder.")
	msgServiceBehindExplain = i18n.Define("server.health.server.service.behind.explain",
		"Changes merged since that build are not live.",
		"Settings › Health: what a server older than its source folder means.")
	msgServiceBehindFix = i18n.Define("server.health.server.service.behind.fix",
		"Build the checkout and restart the server; agents keep running",
		"Settings › Health: a fix; the command is shown beside it.")
)

// loginService is what the check knows of the login service of one
// configuration.
type loginService struct {
	// Kind is the service manager, "systemd" or "launchd"; empty where
	// Delta Agent installs none (another system, Delta Agent's container image).
	Kind string
	// Unusable: the service manager does not answer.
	Unusable  error
	Unit      string
	Installed bool
	Def       serviceDef
	State     serviceState
	// Outside: a Delta Agent server runs for this configuration, but not as
	// the service.
	Outside bool
	// Self is the binary doctor runs as; empty inside the server and for a
	// temporary `go run` build, where there is nothing to compare.
	Self string
	// Version is what the running service reports. Checkout is the source
	// folder its binary was built in, if any, and Behind how many commits
	// that folder has that Version lacks.
	Version  string
	Checkout string
	Behind   int
}

// lookupLoginService finds the login service that serves configPath. A test
// stands it in.
var lookupLoginService = func(ctx context.Context, env checkEnv) loginService {
	if inPlatformImage() {
		return loginService{}
	}
	mgr := newServiceManager(hostOS, os.Getenv, execService)
	if mgr == nil {
		return loginService{}
	}
	ls := loginService{Kind: mgr.Kind()}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := mgr.Usable(ctx); err != nil {
		ls.Unusable = err
		return ls
	}
	cli := serviceCLI{mgr: mgr}
	info, err := cli.findByConfig(serviceConfigPath(env))
	if err != nil || !info.Installed {
		return ls
	}
	ls.Installed, ls.Unit, ls.Def = true, mgr.Unit(info.Name), info.Def
	ls.State, _ = mgr.State(ctx, info.Name)
	if env.server {
		ls.Outside = ls.State.PID != os.Getpid()
		ls.Version = version
	} else {
		ls.Self, _ = serviceBinary(os.Args[0], exec.LookPath)
		if a := askHealth(ctx, env.cfg.Server.Addr); a.db != "" && sameFile(a.db, env.cfg.Server.DB) {
			ls.Outside = !ls.State.Running
			ls.Version = a.version
		}
	}
	if ls.State.Running && !ls.Outside {
		ls.Checkout, ls.Behind = checkoutAhead(ctx, ls.Def.Binary, ls.Version)
	}
	return ls
}

// builtFromRE finds the commit in a version scripts/version.sh or
// resolveVersion made: 1.4.3-dev.3+g1a2b3c4.dirty.
var builtFromRE = regexp.MustCompile(`\+g([0-9a-f]{7,40})(\.dirty)?$`)

// checkoutAhead finds the Delta Agent checkout binary was built in
// (<checkout>/bin/delta-agent) and counts the commits it has that the build
// ver lacks. It is "" and 0 for a binary installed any other way, and for a
// version whose commit the checkout does not know.
func checkoutAhead(ctx context.Context, binary, ver string) (checkout string, ahead int) {
	real, err := filepath.EvalSymlinks(binary)
	if err != nil || filepath.Base(filepath.Dir(real)) != "bin" {
		return "", 0
	}
	root := filepath.Dir(filepath.Dir(real))
	for _, p := range []string{".git", filepath.Join("scripts", "version.sh"), filepath.Join("cmd", "delta-agent")} {
		if _, err := os.Stat(filepath.Join(root, p)); err != nil {
			return "", 0
		}
	}
	// A build of a tag itself carries no commit.
	ref := "v" + strings.TrimSuffix(ver, "+dirty")
	if m := builtFromRE.FindStringSubmatch(ver); m != nil {
		ref = m[1]
	}
	out, err := exec.CommandContext(ctx, "git", "-C", root, "rev-list", "--count", ref+"..HEAD", "--").Output()
	if err != nil {
		return "", 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return "", 0
	}
	return root, n
}

// serviceConfigPath is the config.toml the checks run on.
func serviceConfigPath(env checkEnv) string {
	if env.configPath != "" {
		return config.Expand(env.configPath)
	}
	p, _ := config.DefaultPath()
	return p
}

// serviceCommand is a `delta-agent service` command for env's configuration:
// with --config unless it is the default one.
func serviceCommand(env checkEnv, command string) string {
	cmd := "delta-agent service " + command
	if p := serviceConfigPath(env); p != "" {
		if def, _ := config.DefaultPath(); def == "" || !sameFile(p, def) {
			cmd += " --config " + shellArg(p)
		}
	}
	return cmd
}

// loginServiceCheck words what ls says. ok is false where there is nothing
// to say.
func loginServiceCheck(env checkEnv, ls loginService) (health.Check, bool) {
	if ls.Kind == "" {
		return health.Check{}, false
	}
	c := health.Check{ID: "server.login_service", Group: health.GroupServer, Status: health.Info}
	c.Title, c.TitleMsg = msgServiceTitle.Say(nil)
	args := i18n.Args{"unit": ls.Unit, "pid": ls.State.PID, "binary": ls.Def.Binary}
	st := ls.State
	_, statErr := os.Stat(ls.Def.Binary)
	switch {
	case ls.Unusable != nil:
		c.Summary, c.SummaryMsg = msgServiceUnusable.Say(nil)
		c.Explain, c.ExplainMsg = msgServiceUnusableExplain.Say(nil)
		c.Detail = ls.Unusable.Error()
		c.Fix = health.NewFix(msgServiceUnusableFix, nil)
	case !ls.Installed:
		c.Summary, c.SummaryMsg = msgServiceNone.Say(nil)
		c.Explain, c.ExplainMsg = msgServiceUnusableExplain.Say(nil)
		c.Fix = health.NewFix(msgServiceNoneFix, nil).WithCommand(serviceCommand(env, "install"))
	case errors.Is(statErr, fs.ErrNotExist):
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgServiceBinaryMissing.Say(args)
		c.Explain, c.ExplainMsg = msgServiceBinaryMissingExplain.Say(nil)
		c.Fix = health.NewFix(msgServiceReinstallFix, nil).WithCommand(serviceCommand(env, "install"))
	case st.Running && !ls.Outside && st.Enabled:
		c.Status = health.OK
		c.Summary, c.SummaryMsg = msgServiceRunning.Say(args)
	case st.Running && !ls.Outside:
		c.Summary, c.SummaryMsg = msgServiceRunningOnce.Say(args)
		c.Fix = health.NewFix(msgServiceReinstallFix, nil).WithCommand(serviceCommand(env, "install"))
	case !st.Enabled:
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgServiceDisabled.Say(args)
		c.Fix = health.NewFix(msgServiceReinstallFix, nil).WithCommand(serviceCommand(env, "install"))
	case ls.Outside:
		c.Summary, c.SummaryMsg = msgServiceOutside.Say(args)
		c.Fix = health.NewFix(msgServiceOutsideFix, nil).WithCommand(serviceCommand(env, "start --replace"))
	case st.Failed || st.Restarting:
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgServiceFailed.Say(args)
		c.Explain, c.ExplainMsg = msgServiceFailedExplain.Say(nil)
		c.Detail = st.Detail
		c.Fix = health.NewFix(msgServiceFailedFix, nil).WithCommand(serviceCommand(env, "logs"))
	default:
		c.Summary, c.SummaryMsg = msgServiceStopped.Say(args)
		c.Fix = health.NewFix(msgServiceStartFix, nil).WithCommand(serviceCommand(env, "start"))
	}
	if !ls.Installed || c.Status == health.Warn {
		return c, true
	}
	// The service works, but not on the build one would expect.
	switch {
	case ls.Self != "" && !sameFile(ls.Self, ls.Def.Binary):
		args["self"] = ls.Self
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgServiceOtherBinary.Say(args)
		c.Explain, c.ExplainMsg = msgServiceOtherBinaryExplain.Say(nil)
		// By its path: `delta-agent` on PATH may be yet another file.
		install := shellArg(ls.Self) + " service install --name " + shellArg(ls.Def.Name) +
			" --config " + shellArg(ls.Def.Config)
		c.Fix = health.NewFix(msgServiceOtherBinaryFix, nil).WithCommand(install)
	case ls.Behind > 0:
		args["version"], args["count"], args["checkout"] = ls.Version, ls.Behind, ls.Checkout
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgServiceBehind.Say(args)
		c.Explain, c.ExplainMsg = msgServiceBehindExplain.Say(nil)
		restart := shellArg(filepath.Join(ls.Checkout, "scripts", "restart.sh")) + " --build"
		if p := serviceConfigPath(env); p != "" {
			if def, _ := config.DefaultPath(); def == "" || !sameFile(p, def) {
				restart += " --config " + shellArg(p)
			}
		}
		c.Fix = health.NewFix(msgServiceBehindFix, nil).WithCommand(restart)
	}
	return c, true
}
