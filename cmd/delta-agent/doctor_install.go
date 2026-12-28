package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/termhost"
)

// The checks of the machine Delta Agent is installed on: the
// operating system, the addresses the server listens on and the programs it
// starts. Together with the runtime, agents and storage checks they make
// doctor the install checklist: Delta Agent's first task can run when none
// fails.

// hostOS and hostSupported are this machine's operating system and whether
// the built-in terminal host runs on it; tests stand in another.
var (
	hostOS        = runtime.GOOS
	hostSupported = termhost.Supported
)

// packageManagers are the package managers doctor writes an install command
// for, in the order it looks for them.
var packageManagers = []struct{ binary, install string }{
	{"apt-get", "sudo apt-get install"},
	{"dnf", "sudo dnf install"},
	{"pacman", "sudo pacman -S"},
	{"zypper", "sudo zypper install"},
	{"apk", "sudo apk add"},
	{"brew", "brew install"},
}

// installCommand installs packages with this machine's package manager, or
// is empty when none is known. The packages it is asked for (git, sudo, acl,
// bubblewrap, socat) carry the same name in each of them.
func installCommand(packages ...string) string {
	for _, m := range packageManagers {
		if _, err := exec.LookPath(m.binary); err != nil {
			continue
		}
		install := m.install
		if os.Getuid() == 0 {
			install = strings.TrimPrefix(install, "sudo ")
		}
		return install + " " + strings.Join(packages, " ")
	}
	return ""
}

// --- operating system --------------------------------------------------------

// The operating system checks: a system the server cannot run on, and one
// without the protections that need Linux.
var (
	msgOSTitle = i18n.Define("server.health.server.os.title", "Operating system",
		"Settings › Health: the title of the check whether Delta Agent's server runs on this operating system.")
	msgOSUnsupported = i18n.Define("server.health.server.os.unsupported", "Delta Agent's server does not run on native Windows",
		"Settings › Health: a check's finding. Delta Agent is this product.")
	msgOSUnsupportedExplain = i18n.Define("server.health.server.os.unsupported.explain",
		"It needs Unix file locks, PTYs and signals, which native Windows does not have, so delta-agent serve stops at start instead of running there.",
		"Settings › Health: why the server does not run on Windows. delta-agent serve is a command: keep it.")
	msgOSUnsupportedFix = i18n.Define("server.health.server.os.unsupported.fix",
		"Run Delta Agent inside WSL 2 (see docs/user/getting-started/install.md, Windows: run inside WSL 2), or use its container image (docs/guides/remote.md)",
		"Settings › Health: a fix. WSL 2 is Windows' Linux subsystem; docs/user/getting-started/install.md and docs/guides/remote.md are files: keep them.")
	msgLinuxOnlyTitle = i18n.Define("server.health.security.linuxOnly.title", "Linux-only protections",
		"Settings › Health: the title of the note that names the protections this system does not have.")
	msgLinuxOnly = i18n.Define("server.health.security.linuxOnly",
		"Linux task scopes, per-task memory limits and the separate agent user are unavailable",
		"Settings › Health: a check's finding on macOS, in lower case like the other findings.")
	msgLinuxOnlyExplain = i18n.Define("server.health.security.linuxOnly.explain",
		"Tasks run as you. Builds and browsers can use all available memory, and agents can access your files.",
		"Settings › Health: what running without the Linux-only protections means.")
	msgHostFeaturesTitle = i18n.Define("server.health.security.hostFeatures.title", "Host protections and cleanup",
		"Settings › Health: a note about features that depend on the Linux kernel.")
	msgHostFeatures = i18n.Define("server.health.security.hostFeatures",
		"Linux process memory protection (prctl) and automatic Claude scratchpad cleanup are unavailable",
		"Settings › Health: a finding about the host even when agents run in containers. Keep prctl.")
	msgHostFeaturesExplain = i18n.Define("server.health.security.hostFeatures.explain",
		"Delta Agent cannot disable memory dumps with prctl or check which scratchpads are still in use. OpenCode server loss detection relies on the terminal’s connection warning because child process checks need /proc.",
		"Settings › Health: how the lack of Linux process information affects three host features. Keep /proc and prctl.")
	msgLinuxOnlyFix = i18n.Define("server.health.security.linuxOnly.fix",
		"Turn on [container] isolation (it needs Docker or Podman) and restart the server: containers limit each task's memory and keep agents out of your home",
		"Settings › Health: a fix; the command that turns it on is shown beside it. [container] is a config.toml section: keep it.")
)

// osCheck fails on a system the server does not run on. ok is false
// elsewhere: there is nothing to say.
func osCheck() (health.Check, bool) {
	if hostOS != "windows" {
		return health.Check{}, false
	}
	c := health.Check{ID: "server.os", Group: health.GroupServer, Status: health.Fail}
	c.Title, c.TitleMsg = msgOSTitle.Say(nil)
	c.Summary, c.SummaryMsg = msgOSUnsupported.Say(nil)
	c.Explain, c.ExplainMsg = msgOSUnsupportedExplain.Say(nil)
	c.Fix = health.NewFix(msgOSUnsupportedFix, nil)
	return c, true
}

// linuxOnlyCheck sums up, for a host that is not Linux, the protections that
// are off there. Containers stand in for them.
func linuxOnlyCheck() health.Check {
	c := health.Check{ID: "security.linux_only", Group: health.GroupSecurity, Status: health.Info}
	c.Title, c.TitleMsg = msgLinuxOnlyTitle.Say(nil)
	c.Summary, c.SummaryMsg = msgLinuxOnly.Say(nil)
	c.Explain, c.ExplainMsg = msgLinuxOnlyExplain.Say(nil)
	c.Fix = health.NewFix(msgLinuxOnlyFix, nil).WithCommand("delta-agent config set container.enabled=true")
	return c
}

// Host-side process inspection is unavailable even with container limits.
func hostFeaturesCheck() health.Check {
	c := health.Check{ID: "security.host_features", Group: health.GroupSecurity, Status: health.Info}
	c.Title, c.TitleMsg = msgHostFeaturesTitle.Say(nil)
	c.Summary, c.SummaryMsg = msgHostFeatures.Say(nil)
	c.Explain, c.ExplainMsg = msgHostFeaturesExplain.Say(nil)
	return c
}

// --- listeners -----------------------------------------------------------------

// The listen address checks. {addr} is a network address such as
// 127.0.0.1:8789, {setting} the [server] key that sets it.
var (
	msgPortTitle = i18n.Define("server.health.server.port.title", "Listen address",
		"Settings › Health: the title of the check whether the server can listen on its address and port.")
	msgPortOurs = i18n.Define("server.health.server.port.ours", "Delta Agent's server listens on {addr}",
		"Settings › Health: a check's finding. Delta Agent is this product; {addr} is a network address.")
	msgPortFree = i18n.Define("server.health.server.port.free", "{addr} is free for the server to listen on",
		"Settings › Health: a check's finding. {addr} is a network address.")
	msgPortTaken = i18n.Define("server.health.server.port.taken", "another program already listens on {addr}",
		"Settings › Health: a check's finding. {addr} is a network address.")
	msgPortOther = i18n.Define("server.health.server.port.otherPlatform",
		"another Delta Agent server already listens on {addr} (its database is {db})",
		"Settings › Health: a check's finding. Delta Agent is this product; {addr} is a network address, {db} a file.")
	msgPortDenied = i18n.Define("server.health.server.port.denied", "this account may not listen on {addr}",
		"Settings › Health: a check's finding. {addr} is a network address.")
	msgPortNoAddress = i18n.Define("server.health.server.port.noAddress", "this machine does not have the address of {addr}",
		"Settings › Health: a check's finding. {addr} is a network address with its port.")
	msgPortFailed = i18n.Define("server.health.server.port.failed", "the server cannot listen on {addr}",
		"Settings › Health: a check's finding. {addr} is a network address.")
	msgPortExplain = i18n.Define("server.health.server.port.explain",
		"delta-agent serve stops when it cannot listen there, so neither the web UI nor a task can start.",
		"Settings › Health: what an address the server cannot listen on means. delta-agent serve is a command: keep it.")
	msgPortTakenFix = i18n.Define("server.health.server.port.taken.fix",
		"Set [server] {setting} in config.toml to another port, or stop the program this command shows",
		"Settings › Health: a fix; a command that lists what listens on the port is shown beside it. [server] {setting} is a setting and config.toml a file: keep them.")
	msgPortOtherFix = i18n.Define("server.health.server.port.otherPlatform.fix",
		"Stop that server, or set [server] {setting} in config.toml to another port",
		"Settings › Health: a fix. [server] {setting} is a setting and config.toml a file: keep them.")
	msgPortDeniedFix = i18n.Define("server.health.server.port.denied.fix",
		"Set [server] {setting} to a port from 1024 up, or let this binary use low ports (again after each update)",
		"Settings › Health: a fix; the command that allows low ports is shown beside it on Linux. [server] {setting} is a setting: keep it.")
	msgPortAddressFix = i18n.Define("server.health.server.port.address.fix",
		"Set [server] {setting} in config.toml to an address of this machine, such as 127.0.0.1:8789",
		"Settings › Health: a fix. [server] {setting} is a setting and config.toml a file: keep them.")
)

// checkListeners reports whether the server can listen where [server] says.
// Inside the server it does. Doctor binds each address for a moment, and
// when one is taken asks it whether that is this Delta Agent, already running.
func checkListeners(ctx context.Context, env checkEnv, rep health.Reporter) {
	srv := env.cfg.Server
	listeners := []struct{ id, setting, addr string }{{"server.port", "addr", srv.Addr}}
	if srv.ServesTLS() {
		listeners = append(listeners, struct{ id, setting, addr string }{"server.port.https", "https_addr", srv.HTTPSAddr})
		if srv.HTTPAddr != "" {
			listeners = append(listeners, struct{ id, setting, addr string }{"server.port.http", "http_addr", srv.HTTPAddr})
		}
	}
	// The plain listener says who it is; a server that has this database
	// holds its HTTPS listeners too.
	ours := env.server
	for _, l := range listeners {
		c := health.Check{ID: l.id, Group: health.GroupServer}
		c.Title, c.TitleMsg = msgPortTitle.Say(nil)
		args := i18n.Args{"addr": l.addr, "setting": l.setting}
		finding := msgPortOurs
		var fix *health.Fix
		if !env.server {
			err := tryListen(l.addr)
			switch {
			case err == nil:
				finding = msgPortFree
			case errors.Is(err, syscall.EADDRINUSE):
				db := ""
				if l.setting == "addr" && (!env.cfg.Network.Offline || !config.ListensBeyondLoopback(l.addr)) {
					db = platformDatabase(ctx, l.addr)
					ours = db != "" && sameFile(db, srv.DB)
				}
				switch {
				case ours:
				case db != "":
					args["db"] = db
					finding, fix = msgPortOther, health.NewFix(msgPortOtherFix, args)
				default:
					finding, fix = msgPortTaken, health.NewFix(msgPortTakenFix, args).WithCommand(listenerCommand(l.addr))
				}
			case errors.Is(err, fs.ErrPermission):
				finding, fix = msgPortDenied, health.NewFix(msgPortDeniedFix, args).WithCommand(lowPortCommand())
			case errors.Is(err, syscall.EADDRNOTAVAIL):
				finding, fix = msgPortNoAddress, health.NewFix(msgPortAddressFix, args)
			default:
				finding, fix = msgPortFailed, health.NewFix(msgPortAddressFix, args)
			}
			if fix != nil {
				c.Detail = err.Error()
			}
		}
		c.Status, c.Fix = health.OK, fix
		c.Summary, c.SummaryMsg = finding.Say(args)
		if fix != nil {
			c.Status = health.Fail
			c.Explain, c.ExplainMsg = msgPortExplain.Say(nil)
		}
		rep.Check(c)
	}
}

// tryListen binds addr as the server would and lets it go again.
func tryListen(addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	return ln.Close()
}

// platformDatabase asks whatever listens on addr for Delta Agent's public
// health answer and returns the database that server runs on, or "" when it
// is not a Delta Agent server.
func platformDatabase(ctx context.Context, addr string) string {
	db, _ := platformHealth(ctx, addr)
	return db
}

// platformHealth is platformDatabase with the server's pid, which it tells
// callers on its own machine only (0 when it does not).
func platformHealth(ctx context.Context, addr string) (db string, pid int) {
	a := askHealth(ctx, addr)
	return a.db, a.pid
}

// serverHealth is what a Delta Agent server says of itself in /api/health; it
// is empty when none answers.
type serverHealth struct {
	version, db string
	pid         int
}

func askHealth(ctx context.Context, addr string) serverHealth {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return serverHealth{}
	}
	// A listener on every interface answers on loopback.
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
		if ip != nil && ip.To4() == nil {
			host = "::1"
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort(host, port)+"/api/health", nil)
	if err != nil {
		return serverHealth{}
	}
	// Straight to this machine: never through HTTP_PROXY, never elsewhere.
	client := &http.Client{
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return serverHealth{}
	}
	defer resp.Body.Close()
	var body struct {
		Version string `json:"version"`
		PID     int    `json:"pid"`
		DB      struct {
			Path string `json:"path"`
		} `json:"db"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&body) != nil || body.Version == "" {
		return serverHealth{}
	}
	return serverHealth{version: body.Version, db: body.DB.Path, pid: body.PID}
}

// sameFile reports whether two paths name one file.
func sameFile(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ia, errA := os.Stat(a)
	ib, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(ia, ib)
}

// listenerCommand lists what listens on addr's port.
func listenerCommand(addr string) string {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return ""
	}
	if hostOS == "linux" {
		return fmt.Sprintf("ss -ltnp 'sport = :%s'", port)
	}
	return fmt.Sprintf("lsof -nP -iTCP:%s -sTCP:LISTEN", port)
}

// lowPortCommand lets this binary listen on ports below 1024, on Linux.
func lowPortCommand() string {
	self, err := os.Executable()
	if hostOS != "linux" || err != nil {
		return ""
	}
	return "sudo setcap cap_net_bind_service=+ep " + shellArg(self)
}

// --- programs ------------------------------------------------------------------

// The git identity and sandbox programs checks.
var (
	msgGitIdentityTitle = i18n.Define("server.health.git.identity.title", "git identity",
		"Settings › Health: the title of the check that git knows a name and an email address for commits. git is a program: keep its name.")
	msgGitIdentityOK = i18n.Define("server.health.git.identity.ok", "git has a name and email address for commits",
		"Settings › Health: a check's finding. git is a program: keep its name.")
	msgGitIdentityMissing = i18n.Define("server.health.git.identity.missing", "git has no name and email address for commits",
		"Settings › Health: a check's finding. git is a program: keep its name.")
	msgGitIdentityMissingExplain = i18n.Define("server.health.git.identity.missing.explain",
		"Tasks run, but an agent's commits and merging a task's branch fail in every repository that does not set its own.",
		"Settings › Health: what a git without an identity means.")
	msgGitIdentityFix = i18n.Define("server.health.git.identity.fix", "Set them once for this account, with your own name and address",
		"Settings › Health: a fix; the commands, with placeholders to replace, are shown beside it.")
	msgSandboxToolsTitle = i18n.Define("server.health.tools.sandbox.title", "Claude's command sandbox",
		"Settings › Health: the title of the check of the programs Claude Code's own sandbox needs. Claude is a product name.")
	msgSandboxToolsOK = i18n.Define("server.health.tools.sandbox.ok", "bubblewrap and socat (optional) are installed",
		"Settings › Health: a check's finding. bubblewrap and socat are programs: keep their names.")
	msgSandboxToolsMissing = i18n.Define("server.health.tools.sandbox.missing",
		"{missing} (optional) not found in PATH; Claude tasks in Sandboxed need {count, plural, one {it} other {them}} and stop at start",
		"Settings › Health: a check's finding. {missing} names one or two programs (bwrap, socat); PATH is the search path: keep it. Sandboxed is a permission mode: word it as the panel does.")
	msgSandboxToolsFix = i18n.Define("server.health.tools.sandbox.fix", "Install bubblewrap and socat if you run Claude in Sandboxed",
		"Settings › Health: a fix; the install command is shown beside it. Sandboxed is a permission mode: word it as the panel does.")
)

// gitIdentityCheck reports whether git at path can name a committer. It asks
// git itself, so an identity from the environment or one git works out from
// the account counts; it never repeats the name or address.
func gitIdentityCheck(ctx context.Context, path string) health.Check {
	c := health.Check{ID: "tools.git_identity", Group: health.GroupTools, Status: health.OK}
	c.Title, c.TitleMsg = msgGitIdentityTitle.Say(nil)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "var", "GIT_COMMITTER_IDENT")
	if home, err := os.UserHomeDir(); err == nil {
		cmd.Dir = home
	}
	if err := cmd.Run(); err != nil {
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgGitIdentityMissing.Say(nil)
		c.Explain, c.ExplainMsg = msgGitIdentityMissingExplain.Say(nil)
		c.Fix = health.NewFix(msgGitIdentityFix, nil).
			WithCommand(`git config --global user.name "Your Name" && git config --global user.email "you@example.com"`)
		return c
	}
	c.Summary, c.SummaryMsg = msgGitIdentityOK.Say(nil)
	return c
}

// sandboxToolsCheck reports the programs Claude Code's sandbox runs on on
// Linux. Only the Sandboxed permission mode needs them, so a missing one is
// a note.
func sandboxToolsCheck() health.Check {
	c := health.Check{ID: "tools.claude_sandbox", Group: health.GroupTools, Status: health.OK}
	c.Title, c.TitleMsg = msgSandboxToolsTitle.Say(nil)
	var missing []string
	for _, tool := range []string{"bwrap", "socat"} {
		if _, err := exec.LookPath(tool); err != nil {
			missing = append(missing, tool)
		}
	}
	if len(missing) > 0 {
		c.Status = health.Info
		c.Summary, c.SummaryMsg = msgSandboxToolsMissing.Say(i18n.Args{"missing": strings.Join(missing, ", "), "count": len(missing)})
		c.Fix = health.NewFix(msgSandboxToolsFix, nil).WithCommand(installCommand("bubblewrap", "socat"))
		return c
	}
	c.Summary, c.SummaryMsg = msgSandboxToolsOK.Say(nil)
	return c
}

// existingParent is dir, or the nearest folder above it that exists: where
// the server would create it.
func existingParent(dir string) string {
	for {
		if _, err := os.Stat(dir); err == nil || !errors.Is(err, fs.ErrNotExist) {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return dir
		}
		dir = parent
	}
}

// configCheck is doctor's finding for a config.toml it cannot use. The
// server does not start on it, so this one is doctor's alone and stays
// English.
func configCheck(path string, err error) health.Check {
	return health.Check{
		ID: "server.config", Group: health.GroupServer, Status: health.Fail, Title: "Configuration",
		Summary: "the configuration cannot be used",
		Explain: "delta-agent serve refuses to start on it.",
		Detail:  err.Error(),
		Fix:     &health.Fix{Text: "Correct " + path + ", or move it away to start again with the defaults"},
	}
}
