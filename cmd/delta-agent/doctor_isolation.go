package main

import (
	"bufio"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/orchestrator"
)

// The agent isolation check answers one question: can a task agent become
// root (and so read the server's opened secrets key from memory)? An agent
// runs as [agent_user] when that is set, otherwise as the server's own user.
// The doctor probes that account's real access with access(2) (test -r/-w),
// run as the account itself through the same sudo rule the run wrapper uses,
// so ACLs, groups and directory traversal all count.

// rootGroups are groups whose members can become root without a password,
// with how.
var rootGroups = map[string]i18n.Message{
	"root": msgGroupRoot, "sudo": msgGroupSudo, "wheel": msgGroupSudo, "admin": msgGroupSudo,
	"docker": msgGroupDocker, "lxd": msgGroupPrivileged, "incus-admin": msgGroupPrivileged,
	"libvirt": msgGroupVMs, "disk": msgGroupDisk, "shadow": msgGroupShadow,
}

// The ways an agent can become root or reach the server's state, as the
// isolation probes word them. A path risk names the first path it holds
// for (msgRiskPaths); a group says how its members become root.
var (
	msgGroupRoot = i18n.Define("server.health.security.isolation.group.root", "owns root's files",
		"Settings › Health: how a member of the group root can become root. It follows the group's name in parentheses.")
	msgGroupSudo = i18n.Define("server.health.security.isolation.group.sudo", "sudo with the account's password",
		"Settings › Health: how a member of the group sudo, wheel or admin can become root. sudo is a program: keep its name.")
	msgGroupDocker = i18n.Define("server.health.security.isolation.group.docker", "mounts / into a container",
		"Settings › Health: how a member of the group docker can become root. / is the root folder.")
	msgGroupPrivileged = i18n.Define("server.health.security.isolation.group.privileged", "privileged containers",
		"Settings › Health: how a member of the group lxd or incus-admin can become root.")
	msgGroupVMs = i18n.Define("server.health.security.isolation.group.libvirt", "VMs with host disks",
		"Settings › Health: how a member of the group libvirt can become root: virtual machines given this machine's disks.")
	msgGroupDisk = i18n.Define("server.health.security.isolation.group.disk", "raw disk access",
		"Settings › Health: how a member of the group disk can become root.")
	msgGroupShadow = i18n.Define("server.health.security.isolation.group.shadow", "reads password hashes",
		"Settings › Health: how a member of the group shadow can become root.")
	msgRiskGroup = i18n.Define("server.health.security.isolation.risk.group", "member of group {group} ({why})",
		"Settings › Health: a way to become root. {group} is a group's name; {why} says how its members become root.")
	msgRiskSudo = i18n.Define("server.health.security.isolation.risk.sudo", "sudo works without a password",
		"Settings › Health: a way to become root. sudo is a program: keep its name.")
	msgRiskPaths = i18n.Define("server.health.security.isolation.risk.paths",
		"{risk}: {path}{more, plural, =0 {} other { and # more}}",
		"Settings › Health: what the agent's account can reach, and where. {risk} says what (such as can read the database), {path} is the first path; {more} counts the other paths.")
	msgRiskDockerSocket = i18n.Define("server.health.security.isolation.risk.dockerSocket", "can use a docker socket",
		"Settings › Health: a way to become root. docker is a program.")
	msgRiskWSLInterop = i18n.Define("server.health.security.isolation.risk.wslInterop", "can reach WSL interop (wsl.exe -u root)",
		"Settings › Health: a way to become root on Windows. WSL interop runs Windows programs; wsl.exe -u root is a command: keep it.")
	msgRiskWindowsDrive = i18n.Define("server.health.security.isolation.risk.windowsDrive",
		"can write a Windows drive (a Startup-folder script runs as the Windows user)",
		"Settings › Health: a way to take over the Windows user. Startup is the Windows folder whose scripts run at sign-in.")
	msgRiskDataDir = i18n.Define("server.health.security.isolation.risk.dataDir", "can list the server's data directory",
		"Settings › Health: what the agent user can reach of the server's state.")
	msgRiskSecretsKey = i18n.Define("server.health.security.isolation.risk.secretsKey", "can read the secrets key",
		"Settings › Health: what the agent user can reach of the server's state. The secrets key seals stored connection values.")
	msgRiskDatabase = i18n.Define("server.health.security.isolation.risk.database", "can read the database",
		"Settings › Health: what the agent user can reach of the server's state.")
	msgRiskHome = i18n.Define("server.health.security.isolation.risk.home", "can list the server user's home",
		"Settings › Health: what the agent user can reach of the server's account: its home folder.")
	msgRiskSSH = i18n.Define("server.health.security.isolation.risk.ssh", "can list the server user's ~/.ssh",
		"Settings › Health: what the agent user can reach of the server's account. ~/.ssh is a folder: keep it.")
	msgRiskConfig = i18n.Define("server.health.security.isolation.risk.config", "can read the server's config.toml",
		"Settings › Health: what the agent user can reach of the server's state. config.toml is a file name.")
	msgRiskClaudeCredentials = i18n.Define("server.health.security.isolation.risk.claudeCredentials",
		"can read the server user's Claude credentials",
		"Settings › Health: what the agent user can reach of the server's account: Claude Code's sign-in.")
	msgRiskHomeFiles = i18n.Define("server.health.security.isolation.risk.homeFiles", "can read files in the server user's home",
		"Settings › Health: what an agent in a task container can reach of the server's account.")
	msgRiskEngineSocket = i18n.Define("server.health.security.isolation.risk.engineSocket", "can use a container engine's socket",
		"Settings › Health: a way to become root from inside a task container. A container engine is Docker or Podman.")
)

// The lists the isolation checks show: the ways to become root one per
// line, and what the agent user reaches in one sentence.
var (
	msgListBullet = i18n.Define("server.health.list.bullet", "- {item}",
		"Settings › Health: one item of a list shown one per line. {item} is the item.")
	msgListLines = i18n.Define("server.health.list.lines", "{first}\n{rest}",
		"Settings › Health: joins a list shown one item per line. {first} is an item, {rest} the rest of the list.")
	msgListSemicolons = i18n.Define("server.health.list.semicolons", "{first}; {rest}",
		"Settings › Health: joins a list inside a sentence. {first} is an item, {rest} the rest of the list.")
)

// isolationProbe is the sh script run as the agent. Each argument is
// "<test>:<path>"; the script prints the arguments the account passes, then
// its groups and whether sudo works without a password.
const isolationProbe = `for a; do
  k=${a%%:*}; p=${a#*:}
  case $k in
    w) [ -w "$p" ] && echo "$a";;
    r) [ -r "$p" ] && echo "$a";;
    l) ls -- "$p" >/dev/null 2>&1 && echo "$a";;
  esac
done
for g in $(id -Gn); do echo "g:$g"; done
sudo -n true </dev/null >/dev/null 2>&1 && echo "s:sudo"
exit 0`

// isolationTarget names one probed path and what it means when it passes.
type isolationTarget struct {
	test string // w, r or l
	path string
	risk i18n.Message
	root bool // passing means the account can become root
}

// agentUserSetup is the fix for an agent user that is not set up.
var agentUserSetup = health.NewFix(i18n.Define("server.health.security.agentUser.setup",
	"Set up the agent user, then restart the server",
	"Settings › Health: a fix; the command is shown beside it. The agent user is the separate account agents run as."),
	nil).WithCommand(agentUserSetupCommand)

// The agent user and agent isolation checks. The agent user is the separate
// account agents run as ([agent_user]); {user} is its name, {who} the
// account agents run as (the agent user, or the server's own).
var (
	msgAgentUserTitle = i18n.Define("server.health.security.agentUser.title", "Agent user",
		"Settings › Health: the title of the check of the separate account agents run as.")
	msgAgentUserCannotStart = i18n.Define("server.health.security.agentUser.cannotStart",
		"Agents cannot start until it is fixed: Delta Agent never falls back to running them as you.",
		"Settings › Health: what a broken agent user means.")
	msgAgentUserMissing = i18n.Define("server.health.security.agentUser.missing", "agent user {user} does not exist",
		"Settings › Health: a check's finding, in lower case like the other findings. {user} is an account name.")
	msgAgentUserNoSudo = i18n.Define("server.health.security.agentUser.noSudo", "agent user {user}: sudo not found",
		"Settings › Health: a check's finding. sudo is a program: keep its name.")
	msgAgentUserInstallSudo = i18n.Define("server.health.security.agentUser.installSudo",
		"Install sudo, then set up the agent user", "Settings › Health: a fix; the command is shown beside it.")
	msgAgentUserNoRule = i18n.Define("server.health.security.agentUser.noRule",
		"agent user {user}: {me} cannot start processes as it without a password",
		"Settings › Health: a check's finding. {me} is the server's account name.")
	msgAgentUserOK = i18n.Define("server.health.security.agentUser.ok", "agent user {user} (started through sudo -u)",
		"Settings › Health: a check's finding. sudo -u is a command: keep it.")
	msgACLMissing = i18n.Define("server.health.security.acl.missing", "{tool} not found",
		"Settings › Health: a program is not installed. {tool} is its name (setfacl or getfacl).")
	msgACLMissingExplain = i18n.Define("server.health.security.acl.missing.explain",
		"Delta Agent grants the agent user access to each task's worktree with ACLs. "+
			"Agents cannot start until it is fixed: Delta Agent never falls back to running them as you.",
		"Settings › Health: why the ACL programs are needed. ACLs are a file system's access lists.")
	msgACLFix = i18n.Define("server.health.security.acl.fix", "Install the acl package with your system's package manager",
		"Settings › Health: a fix. acl is a package's name: keep it.")
	msgIsolationTitle = i18n.Define("server.health.security.isolation.title", "Agent isolation",
		"Settings › Health: the title of the check whether an agent can become root or read the server's state.")
	msgIsolationUnprobed = i18n.Define("server.health.security.isolation.unprobed", "agent isolation: could not probe {who}",
		"Settings › Health: a check's finding. {who} is an account name.")
	msgIsolationRoot = i18n.Define("server.health.security.isolation.root", "agent isolation: {who} can become root: {risk}",
		"Settings › Health: a check's finding. {who} is an account name; {risk} is how (such as member of group docker), worded by its own message.")
	msgIsolationRootMany = i18n.Define("server.health.security.isolation.rootMany",
		"agent isolation: {who} can become root in {count, plural, one {# way} other {# ways}}",
		"Settings › Health: a check's finding. {who} is an account name; the ways are listed below it.")
	msgIsolationRootExplain = i18n.Define("server.health.security.isolation.root.explain",
		"{risks, select, none {} other {{risks}\n}}An agent that can become root can read the server's memory, the opened secrets key included, "+
			"and everything on this machine.{asYou, select, yes { Agents run as you.} other {}}",
		"Settings › Health: what an agent that can become root means. {risks} is none, or the list of the ways, one per line, on the lines before the text.")
	msgIsolationFixSeparate = i18n.Define("server.health.security.isolation.fix.separate",
		"Run agents as a separate account: set up the agent user, set [agent_user] name, and restart; or turn on [container] isolation",
		"Settings › Health: a fix. [agent_user] name and [container] are settings: keep them.")
	msgIsolationFixRemove = i18n.Define("server.health.security.isolation.fix.remove",
		"Remove the agent user's access listed here; setting it up again covers each one",
		"Settings › Health: a fix; the command is shown beside it.")
	msgIsolationExposed = i18n.Define("server.health.security.isolation.exposed", "agent isolation: {who} {exposures}",
		"Settings › Health: a check's finding. {who} is an account name; {exposures} lists what it can reach (such as can read the database: /path).")
	msgIsolationExposedExplain = i18n.Define("server.health.security.isolation.exposed.explain",
		"The agent user can read the server's own state, which holds every task and the sealed secrets.",
		"Settings › Health: what an agent user that reads the server's state means.")
	msgIsolationOK = i18n.Define("server.health.security.isolation.ok",
		"agent isolation: {who} cannot become root or read the server's state",
		"Settings › Health: a check's finding. {who} is an account name.")
)

// checkAgentIsolation reports the agent-user checks and probes whether the
// account agents run as can become root.
func checkAgentIsolation(ctx context.Context, cfg config.Config, rep health.Reporter) {
	me, _ := user.Current()
	meName := "this user"
	if me != nil {
		meName = me.Username
	}
	// check is a finding titled by title (nil: a program's name, which
	// stays) and summed up by m.
	check := func(id string, status health.Status, title *i18n.Message, m i18n.Message, args i18n.Args) health.Check {
		c := health.Check{ID: "security." + id, Group: health.GroupSecurity, Status: status}
		if title != nil {
			c.Title, c.TitleMsg = title.Say(nil)
		}
		c.Summary, c.SummaryMsg = m.Say(args)
		return c
	}
	var run func(ctx context.Context, args []string) (string, error)
	who := meName
	au := cfg.AgentUser
	if au.Enabled() {
		who = au.Name
		args := i18n.Args{"user": au.Name, "me": meName}
		cannotStart := func(c *health.Check) { c.Explain, c.ExplainMsg = msgAgentUserCannotStart.Say(nil) }
		if _, err := user.Lookup(au.Name); err != nil {
			c := check("agent_user", health.Fail, &msgAgentUserTitle, msgAgentUserMissing, args)
			cannotStart(&c)
			c.Fix = agentUserSetup
			rep.Check(c)
			return
		}
		sudo, err := exec.LookPath("sudo")
		if err != nil {
			c := check("agent_user", health.Fail, &msgAgentUserTitle, msgAgentUserNoSudo, args)
			cannotStart(&c)
			c.Fix = health.NewFix(msgAgentUserInstallSudo, nil).WithCommand(agentUserSetup.Command)
			if install := health.InstallCommand("sudo"); install != "" {
				c.Fix.WithCommand(install + " && " + agentUserSetup.Command)
			}
			rep.Check(c)
			return
		}
		cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		out, err := exec.CommandContext(cctx, sudo, "-n", "-u", au.Name, "-H", "--", "/bin/true").CombinedOutput()
		cancel()
		if err != nil {
			c := check("agent_user", health.Fail, &msgAgentUserTitle, msgAgentUserNoRule, args)
			cannotStart(&c)
			c.Detail, c.Fix = firstLine(string(out), err), agentUserSetup
			rep.Check(c)
			return
		}
		rep.Check(check("agent_user", health.OK, &msgAgentUserTitle, msgAgentUserOK, args))
		rep.Check(checkSudoPty(ctx, sudo, au.Name))
		rep.Check(checkAgentHomeView(au.HomeView))
		for _, tool := range []string{"setfacl", "getfacl"} {
			if _, err := exec.LookPath(tool); err != nil {
				c := check("acl."+tool, health.Fail, nil, msgACLMissing, i18n.Args{"tool": tool})
				c.Title = tool
				c.Explain, c.ExplainMsg = msgACLMissingExplain.Say(nil)
				c.Fix = health.NewFix(msgACLFix, nil).WithCommand(health.InstallCommand("acl"))
				rep.Check(c)
			}
		}
		run = func(ctx context.Context, args []string) (string, error) {
			argv := append([]string{"-n", "-u", au.Name, "-H", "--", "/bin/sh", "-c", isolationProbe, "probe"}, args...)
			cmd := exec.CommandContext(ctx, sudo, argv...)
			cmd.Dir = "/"
			out, err := cmd.Output()
			return string(out), err
		}
	} else {
		run = func(ctx context.Context, args []string) (string, error) {
			argv := append([]string{"-c", isolationProbe, "probe"}, args...)
			out, err := exec.CommandContext(ctx, "/bin/sh", argv...).Output()
			return string(out), err
		}
	}

	targets := isolationTargets(cfg, au.Enabled())
	args := make([]string, 0, len(targets))
	for _, t := range targets {
		args = append(args, t.test+":"+t.path)
	}
	pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	out, err := run(pctx, args)
	cancel()
	whoArgs := i18n.Args{"who": who}
	if err != nil {
		c := check("isolation", health.Warn, &msgIsolationTitle, msgIsolationUnprobed, whoArgs)
		c.Detail = err.Error()
		rep.Check(c)
		return
	}
	rootRisks, exposures := isolationFindings(out, targets)
	for _, c := range isolationChecks(who, au.Enabled(), rootRisks, exposures) {
		rep.Check(c)
	}
}

// isolationChecks are the agent isolation findings: who, the account
// agents run as (a separate agent user, or the server's own), can become
// root by rootRisks and reach the server's state by exposures.
func isolationChecks(who string, separate bool, rootRisks, exposures []*i18n.Msg) []health.Check {
	check := func(id string, m i18n.Message, args i18n.Args) health.Check {
		c := health.Check{ID: "security." + id, Group: health.GroupSecurity, Status: health.Warn}
		c.Title, c.TitleMsg = msgIsolationTitle.Say(nil)
		c.Summary, c.SummaryMsg = m.Say(args)
		return c
	}
	if len(rootRisks) == 0 && len(exposures) == 0 {
		c := check("isolation", msgIsolationOK, i18n.Args{"who": who})
		c.Status = health.OK
		return []health.Check{c}
	}
	var out []health.Check
	if len(rootRisks) > 0 {
		explain := i18n.Args{"risks": "none", "asYou": yesNo(!separate)}
		fix := health.NewFix(msgIsolationFixRemove, nil).WithCommand(agentUserSetup.Command)
		if !separate {
			fix = health.NewFix(msgIsolationFixSeparate, nil).WithCommand(agentUserSetup.Command)
			// A separate account needs Linux; containers stand in for it.
			if hostOS != "linux" {
				fix = linuxOnlyCheck().Fix
			}
		}
		c := check("isolation.root", msgIsolationRoot, i18n.Args{"who": who, "risk": rootRisks[0]})
		if len(rootRisks) > 1 {
			c = check("isolation.root", msgIsolationRootMany, i18n.Args{"who": who, "count": len(rootRisks)})
			bullets := make([]*i18n.Msg, len(rootRisks))
			for i, r := range rootRisks {
				bullets[i] = msgListBullet.Msg(i18n.Args{"item": r})
			}
			explain["risks"] = i18n.List(msgListLines, bullets)
		}
		c.Explain, c.ExplainMsg = msgIsolationRootExplain.Say(explain)
		c.Fix = fix
		out = append(out, c)
	}
	if len(exposures) > 0 {
		c := check("isolation.exposure", msgIsolationExposed, i18n.Args{"who": who, "exposures": i18n.List(msgListSemicolons, exposures)})
		c.Explain, c.ExplainMsg = msgIsolationExposedExplain.Say(nil)
		c.Fix = agentUserSetup
		out = append(out, c)
	}
	return out
}

// isolationFindings turns probe output into root risks and other exposures,
// each once, in the order the probe found them. A path risk names its
// first path and counts the rest.
func isolationFindings(out string, targets []isolationTarget) (rootRisks, exposures []*i18n.Msg) {
	byArg := map[string]isolationTarget{}
	for _, t := range targets {
		byArg[t.test+":"+t.path] = t
	}
	type finding struct {
		msg   *i18n.Msg    // a group or sudo
		risk  i18n.Message // a path risk, found at paths
		paths []string
		root  bool
	}
	var found []*finding
	byKey := map[string]*finding{}
	add := func(key string, f finding) *finding {
		if p, ok := byKey[key]; ok {
			return p
		}
		byKey[key] = &f
		found = append(found, &f)
		return &f
	}
	sc := bufio.NewScanner(strings.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case strings.HasPrefix(line, "g:"):
			if why, ok := rootGroups[line[2:]]; ok {
				add(line, finding{msg: msgRiskGroup.Msg(i18n.Args{"group": line[2:], "why": why.Msg(nil)}), root: true})
			}
		case line == "s:sudo":
			add(line, finding{msg: msgRiskSudo.Msg(nil), root: true})
		default:
			if t, ok := byArg[line]; ok {
				f := add("t:"+t.risk.Key(), finding{risk: t.risk, root: t.root})
				f.paths = append(f.paths, t.path)
			}
		}
	}
	for _, f := range found {
		m := f.msg
		if m == nil {
			m = msgRiskPaths.Msg(i18n.Args{"risk": f.risk.Msg(nil), "path": f.paths[0], "more": len(f.paths) - 1})
		}
		if f.root {
			rootRisks = append(rootRisks, m)
		} else {
			exposures = append(exposures, m)
		}
	}
	return rootRisks, exposures
}

// isolationTargets lists the paths that give root or expose the server.
// Server-state targets are probed only for a separate agent user: the
// server's own user reads its own files by definition.
func isolationTargets(cfg config.Config, separate bool) []isolationTarget {
	var ts []isolationTarget
	for _, s := range dockerSockets() {
		ts = append(ts, isolationTarget{"w", s, msgRiskDockerSocket, true})
	}
	if wslInteropEnabled() {
		for _, s := range interopSockets() {
			ts = append(ts, isolationTarget{"w", s, msgRiskWSLInterop, true})
		}
	}
	for _, m := range windowsMounts() {
		ts = append(ts, isolationTarget{"w", m, msgRiskWindowsDrive, true})
	}
	if !separate {
		return ts
	}
	data := cfg.Storage.DataDir
	key, err := orchestrator.SecretsKeyPath(cfg)
	if err != nil {
		key = filepath.Join(data, "secrets.key")
	}
	ts = append(ts,
		isolationTarget{"l", data, msgRiskDataDir, false},
		isolationTarget{"r", key, msgRiskSecretsKey, false},
		isolationTarget{"r", cfg.Server.DB, msgRiskDatabase, false},
	)
	if home, err := os.UserHomeDir(); err == nil {
		ts = append(ts,
			isolationTarget{"l", home, msgRiskHome, false},
			isolationTarget{"l", filepath.Join(home, ".ssh"), msgRiskSSH, false},
			isolationTarget{"r", filepath.Join(home, ".config", "delta-agent", "config.toml"), msgRiskConfig, false},
			isolationTarget{"r", filepath.Join(home, ".claude", ".credentials.json"), msgRiskClaudeCredentials, false},
		)
	}
	return ts
}

// dockerSockets finds docker daemon sockets: the standard paths and Docker
// Desktop's WSL integration sockets.
func dockerSockets() []string {
	var out []string
	for _, p := range []string{"/var/run/docker.sock", "/run/docker.sock", "/run/podman/podman.sock"} {
		if isSocket(p) {
			out = append(out, p)
		}
	}
	_ = filepath.WalkDir("/mnt/wsl", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return fs.SkipDir
		}
		if d.IsDir() && strings.Count(path, "/") > 6 {
			return fs.SkipDir
		}
		// Every Docker Desktop socket counts: backend.sock drives the
		// daemon's settings as much as the API socket drives containers.
		if d.Type()&fs.ModeSocket != 0 && (strings.Contains(d.Name(), "docker") || strings.Contains(path, "/docker-desktop")) {
			out = append(out, path)
		}
		return nil
	})
	return dedupe(out)
}

// wslInteropEnabled reports whether the kernel runs Windows binaries through
// WSL interop.
func wslInteropEnabled() bool {
	b, err := os.ReadFile("/proc/sys/fs/binfmt_misc/WSLInterop")
	return err == nil && strings.HasPrefix(strings.TrimSpace(string(b)), "enabled")
}

// interopSockets are the sockets a Windows binary started from WSL talks
// through. Reaching any of them is reaching Windows.
func interopSockets() []string {
	var out []string
	if p := os.Getenv("WSL_INTEROP"); p != "" {
		out = append(out, p)
	}
	matches, _ := filepath.Glob("/run/WSL/*_interop")
	out = append(out, matches...)
	return dedupe(out)
}

// windowsMounts are the drvfs (Windows drive) mount points.
func windowsMounts() []string {
	f, err := os.Open("/proc/self/mounts")
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 4 {
			continue
		}
		if fields[2] == "drvfs" || (fields[2] == "9p" && strings.Contains(fields[3], "aname=drvfs")) {
			out = append(out, strings.ReplaceAll(fields[1], `\040`, " "))
		}
	}
	return dedupe(out)
}

// checkStateDirPerms warns when the data directory, the database or the
// secrets key is readable by anyone but the server's user. The server
// tightens these at start; a warning means it has not run since, or an
// entry belongs to someone else.
func checkStateDirPerms(cfg config.Config) health.Check {
	var loose []string
	check := func(path string, dir bool) {
		info, err := os.Stat(path)
		if err != nil {
			return
		}
		perm := info.Mode().Perm()
		bad := perm&0o077 != 0
		if dir {
			// A group execute bit is the ACL mask of an agent's traverse
			// grant, not a group permission.
			bad = perm&0o067 != 0
		}
		if bad {
			loose = append(loose, fmt.Sprintf("%s (%04o)", path, perm))
		}
	}
	check(cfg.Storage.DataDir, true)
	check(cfg.Server.DB, false)
	if key, err := orchestrator.SecretsKeyPath(cfg); err == nil {
		check(key, false)
	}
	check(filepath.Join(cfg.Storage.DataDir, "server.log"), false)
	c := health.Check{ID: "storage.permissions", Group: health.GroupStorage}
	c.Title, c.TitleMsg = msgStatePermsTitle.Say(nil)
	if len(loose) > 0 {
		c.Status = health.Warn
		c.Summary, c.SummaryMsg = msgStatePermsLoose.Say(i18n.Args{"paths": strings.Join(loose, ", ")})
		c.Explain, c.ExplainMsg = msgStatePermsLooseExplain.Say(nil)
		c.Fix = health.NewFix(msgStatePermsFix, nil).WithAction("state.secure", actionRestrictNow)
		return c
	}
	c.Status = health.OK
	c.Summary, c.SummaryMsg = msgStatePermsOK.Say(nil)
	return c
}

// The state permissions and agent home view checks.
var (
	msgStatePermsTitle = i18n.Define("server.health.storage.permissions.title", "State permissions",
		"Settings › Health: the title of the check of who can read Delta Agent's data directory, database and secrets key.")
	msgStatePermsLoose = i18n.Define("server.health.storage.permissions.loose", "state readable by other users: {paths}",
		"Settings › Health: a check's finding, in lower case like the other findings. {paths} lists paths with their modes, such as /data (0755).")
	msgStatePermsLooseExplain = i18n.Define("server.health.storage.permissions.loose.explain",
		"Other accounts on this machine can read tasks, conversations or the secrets key. delta-agent serve restricts them when it starts.",
		"Settings › Health: what state readable by others means. delta-agent serve is a command: keep it.")
	msgStatePermsFix = i18n.Define("server.health.storage.permissions.fix",
		"Restrict them to the server's user (restarting the server does the same)",
		"Settings › Health: a fix the server can perform with a button.")
	msgStatePermsOK = i18n.Define("server.health.storage.permissions.ok", "state directory readable only by the server's user",
		"Settings › Health: a check's finding.")
	msgHomeViewTitle = i18n.Define("server.health.security.homeView.title", "Agent home view",
		"Settings › Health: the title of the check of the mounted view through which the server reads the agent user's home.")
	msgHomeViewExplain = i18n.Define("server.health.security.homeView.explain",
		"The server reads the agent user's transcripts through this view. Agents cannot start until it is mounted.",
		"Settings › Health: why the agent home view matters. The agent user is the separate account agents run as.")
	msgHomeViewMissing = i18n.Define("server.health.security.homeView.missing", "agent home view {path} is missing",
		"Settings › Health: a check's finding. {path} is a folder.")
	msgHomeViewUnmounted = i18n.Define("server.health.security.homeView.unmounted", "agent home view {path} is not mounted",
		"Settings › Health: a check's finding. {path} is a folder.")
	msgHomeViewFix = i18n.Define("server.health.security.homeView.fix", "Start the service that mounts it",
		"Settings › Health: a fix; the command is shown beside it.")
	msgHomeViewOK = i18n.Define("server.health.security.homeView.ok", "agent home view {path}",
		"Settings › Health: the agent home view is mounted. {path} is a folder.")
)

// checkAgentHomeView reports whether the view of the agent's home is mounted.
func checkAgentHomeView(view string) health.Check {
	c := health.Check{ID: "security.agent_home_view", Group: health.GroupSecurity}
	c.Title, c.TitleMsg = msgHomeViewTitle.Say(nil)
	args := i18n.Args{"path": view}
	info, err := os.Stat(view)
	parent, perr := os.Stat(filepath.Dir(view))
	if err != nil || perr != nil || !info.IsDir() {
		c.Status, c.Fix = health.Fail, agentUserSetup
		c.Summary, c.SummaryMsg = msgHomeViewMissing.Say(args)
		c.Explain, c.ExplainMsg = msgHomeViewExplain.Say(nil)
		return c
	}
	if sameDevice(info, parent) {
		c.Status = health.Fail
		c.Summary, c.SummaryMsg = msgHomeViewUnmounted.Say(args)
		c.Explain, c.ExplainMsg = msgHomeViewExplain.Say(nil)
		c.Fix = health.NewFix(msgHomeViewFix, nil).WithCommand("sudo systemctl start delta-agent-home.service")
		return c
	}
	c.Status = health.OK
	c.Summary, c.SummaryMsg = msgHomeViewOK.Say(args)
	return c
}

func isSocket(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode()&os.ModeSocket != 0
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func firstLine(out string, err error) string {
	s := strings.TrimSpace(out)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return err.Error()
	}
	return s
}
