package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/health"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/sandbox"
	"deltaagent.app/delta-agent/internal/taskhome"
)

// sandboxLoginRefusal says why kind cannot sign in with --sandbox, "" when it
// can. known is false for a kind this configuration does not have, which is
// only right for a runner's data directory.
func sandboxLoginRefusal(dataDir, kind string, known bool) string {
	if !known {
		return fmt.Sprintf("%q is not an agent here: take claude, codex, opencode, agy or the kind of an agent you added", kind)
	}
	if taskhome.SignInDir(dataDir, kind) == "" && taskhome.AgentDir(dataDir, kind) == "" {
		return fmt.Sprintf("%q cannot name a home folder", kind)
	}
	return ""
}

// agentHomeLogin signs kind in, in the home its sandboxed tasks share
// (taskhome.AgentDir), and returns the exit code. run starts the CLI there.
// Tasks write in that home, so the CLI only ever starts in a container or a
// box: a hook left there must not reach this machine's files. It does have the
// network for as long as the sign-in takes. An added Claude account signs in
// in its own folder there, which run gets as a variable.
func agentHomeLogin(cfg config.Config, kind, account string, run func(home taskhome.Home, env []string) int) int {
	home, err := taskhome.MakeAgentHome(cfg.Storage.DataDir, kind)
	if err != nil {
		fmt.Fprintf(os.Stderr, "delta-agent container: %v\n", err)
		return 1
	}
	where, env, whose := home.Dir, []string(nil), kind+"'s sandboxed tasks"
	if account != "" {
		if where, err = taskhome.MakeClaudeAccount(home.Dir, account); err != nil {
			fmt.Fprintf(os.Stderr, "delta-agent container: the account's folder: %v\n", err)
			return 1
		}
		env, whose = []string{"CLAUDE_CONFIG_DIR=" + where}, "The sandboxed tasks of Claude account "+account
	}
	if code := run(home, env); code != 0 {
		return code
	}
	if signedIn, ok := taskhome.AgentSignedIn(cfg.Storage.DataDir, kind, account); ok && !signedIn {
		fmt.Fprintf(os.Stderr, "delta-agent container: %s left no sign-in in %s\n", kind, where)
		return 1
	}
	fmt.Printf("%s on this machine now start with what is in %s.\n", whose, where)
	return 0
}

// containerAgentHomeLogin is agentHomeLogin with argv in a container.
func containerAgentHomeLogin(ctx context.Context, cfg config.Config, rt container.Runtime, plan container.ImagePlan, kind, account string, argv []string) int {
	return agentHomeLogin(cfg, kind, account, func(home taskhome.Home, env []string) int {
		if len(env) > 0 {
			argv = slices.Concat([]string{"env"}, env, argv)
		}
		return runInteractiveContainer(ctx, cfg, rt, plan, "", cliHome{
			dir: home.Dir, mounts: home.Mounts, passwd: taskhome.PasswdDir(home.Dir, filepath.Join(cfg.Storage.DataDir, "container")),
		}, argv)
	})
}

// boxAgentHomeLogin is agentHomeLogin with argv, this machine's own CLI, in
// bubblewrap: with this machine's network and nothing else of it.
func boxAgentHomeLogin(ctx context.Context, cfg config.Config, kind, account string, argv []string) int {
	return agentHomeLogin(cfg, kind, account, func(home taskhome.Home, env []string) int {
		code, err := runLoginBox(ctx, cfg, home.Dir, env, argv)
		if err != nil {
			fmt.Fprintf(os.Stderr, "delta-agent container: start %s in the sandbox: %v\n", kind, err)
			return 1
		}
		return code
	})
}

// loginBoxSelf is the program that starts the box; a test stubs it.
var loginBoxSelf = os.Executable

// runLoginBox runs argv with env in a box with home on this terminal and
// returns its exit code.
func runLoginBox(ctx context.Context, cfg config.Config, home string, env, argv []string) (int, error) {
	bwrap, err := sandboxBubblewrap(ctx, "")
	if err != nil {
		return 0, err
	}
	self, err := loginBoxSelf()
	if err != nil {
		return 0, err
	}
	path, err := exec.LookPath(argv[0])
	if err == nil {
		path, err = filepath.Abs(path)
	}
	if err != nil {
		return 0, err
	}
	program, err := sandbox.FindProgram(path)
	if err != nil {
		return 0, err
	}
	// Beside the home, where no task reaches it.
	dir, err := os.MkdirTemp(filepath.Dir(home), "login-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(dir)
	box := sandbox.Box{Home: home, Etc: dir, Workdir: home, Self: self, Network: true}
	if err := sandbox.WriteEtc(box.Etc, home, true); err != nil {
		return 0, err
	}
	if box.Tools, box.Dirs, err = sandbox.ToolFolders(cfg.Sandbox.ToolFolders); err != nil {
		return 0, err
	}
	box.Tools, box.Dirs = append(box.Tools, program.Mounts...), append(program.Dirs, box.Dirs...)
	spec, err := box.Spec(bwrap, loginEnv, append([]string{"DISABLE_AUTOUPDATER=1"}, env...), append([]string{program.Path}, argv[1:]...))
	if err != nil {
		return 0, err
	}
	file := filepath.Join(dir, "spec.json")
	if err := spec.Write(file); err != nil {
		return 0, err
	}
	return runHere(exec.CommandContext(ctx, self, sandbox.CommandExec, file))
}

// runHere runs cmd on this terminal and returns its exit code.
func runHere(cmd *exec.Cmd) (int, error) {
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return max(exit.ExitCode(), 1), nil
	}
	return 0, err
}

// containerSandboxLogin is sandboxLogin with argv in a container.
func containerSandboxLogin(ctx context.Context, cfg config.Config, rt container.Runtime, plan container.ImagePlan, kind string, argv []string) int {
	return sandboxLogin(cfg, kind, func(login *taskhome.Login) int {
		return runInteractiveContainer(ctx, cfg, rt, plan, "", cliHome{
			dir: login.Home, mounts: login.Mounts, passwd: filepath.Join(login.Home, ".passwd"),
		}, argv)
	})
}

// signsInHere reports whether a sign-in for the sandbox runs this machine's
// own CLI: with containers off, bubblewrap starts that one for the tasks. A
// runner's data directory is for containers, the only sandbox a runner has.
func signsInHere(cfg config.Config, goos, dataDir string) bool {
	return !cfg.Container.Enabled && goos == "linux" && dataDir == ""
}

// loginEnv are the variables the machine's own CLI signs in with. Without the
// desktop's, it prints the address instead of opening a browser in the home
// made for signing in, and keeps its sign-in in a file, not in a keyring.
var loginEnv = []string{
	"PATH", "TERM", "COLORTERM", "LANG", "LANGUAGE", "LC_ALL", "LC_CTYPE", "LC_MESSAGES",
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "http_proxy", "https_proxy", "no_proxy", "all_proxy",
	"SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS",
}

// machineSandboxLogin is sandboxLogin with argv on this machine, in that home.
func machineSandboxLogin(ctx context.Context, cfg config.Config, kind string, argv []string) int {
	return sandboxLogin(cfg, kind, func(login *taskhome.Login) int {
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Dir, cmd.Env = login.Home, []string{"HOME=" + login.Home}
		for _, name := range loginEnv {
			if v, ok := os.LookupEnv(name); ok {
				cmd.Env = append(cmd.Env, name+"="+v)
			}
		}
		code, err := runHere(cmd)
		if err != nil {
			fmt.Fprintf(os.Stderr, "delta-agent container: start %s on this machine: %v\n", kind, err)
			return 1
		}
		return code
	})
}

// sandboxLogin signs kind in for its sandboxed tasks: run starts the CLI in a
// home made for it alone, and only the sign-in stays, in kind's sign-in
// folder. It returns the exit code.
func sandboxLogin(cfg config.Config, kind string, run func(*taskhome.Login) int) int {
	fail := func(err error) int {
		fmt.Fprintf(os.Stderr, "delta-agent container: %v\n", err)
		return 1
	}
	login, err := taskhome.NewLogin(cfg.Storage.DataDir, kind)
	if err != nil {
		return fail(err)
	}
	defer func() {
		if err := login.Close(); err != nil {
			fmt.Fprintf(os.Stderr, "delta-agent container: remove %s: %v\n", login.Home, err)
		}
	}()
	code := run(login)
	signedIn, err := login.Finish()
	if err != nil {
		return fail(err)
	}
	if code != 0 {
		return code
	}
	if !signedIn {
		return fail(fmt.Errorf("%s left no sign-in in %s", kind, taskhome.SignInDir(cfg.Storage.DataDir, kind)))
	}
	fmt.Printf("%s is signed in for its sandboxed tasks on this machine.\n", kind)
	return 0
}

var (
	msgSandboxSignInTitle = i18n.Define("server.health.container.sandboxSignIn.title", "{agent} in projects with the sandbox on",
		"Settings › Health: the title of a check. {agent} is an agent CLI's name.")
	msgSandboxSignedIn = i18n.Define("server.health.container.sandboxSignIn.ok", "sandbox: {kind} is signed in for its sandboxed tasks",
		"Settings › Health: {kind} is the agent's kind, such as codex.")
	msgSandboxSignedOut = i18n.Define("server.health.container.sandboxSignIn.missing", "sandbox: {kind} is not signed in for its sandboxed tasks",
		"Settings › Health: {kind} is the agent's kind, such as codex.")
	msgSandboxSignedOutExplain = i18n.Define("server.health.container.sandboxSignIn.missing.explain",
		"In a project with the sandbox on, {agent} signs in apart from the container home. Its tasks there do not start without a sign-in. Nothing is wrong if you use {agent} only in other projects.",
		"Settings › Health: what the missing sign-in means. {agent} is an agent CLI's name.")
	msgSandboxSignInFix = i18n.Define("server.health.container.sandboxSignIn.fix", "Sign it in for the sandbox",
		"Settings › Health: a fix; the command is shown beside it.")
)

// checkSandboxSignIns reports, once a project has the sandbox on, the agents
// that need a sign-in of their own there. Claude Code needs none while Delta
// Agent holds one.
func checkSandboxSignIns(ctx context.Context, cfg config.Config, rep health.Reporter) {
	projects, err := storedProjects(ctx, cfg)
	if err != nil || !slices.ContainsFunc(projects, func(p model.Project) bool { return p.Sandbox }) {
		// An unreadable database has a check of its own.
		return
	}
	for _, kind := range cfg.AgentKinds() {
		signedIn, ok := taskhome.SignedIn(cfg.Storage.DataDir, kind)
		if !ok {
			signedIn, ok = taskhome.AgentSignedIn(cfg.Storage.DataDir, kind, "")
			ok = ok && (signedIn || heldAgentLogins(ctx, cfg)[kind] == 0)
		}
		if !ok {
			continue
		}
		args := i18n.Args{"kind": kind, "agent": agentLabel(kind)}
		c := health.Check{ID: "container." + kind + ".sandbox_signed_in", Group: health.GroupContainer, Status: health.OK}
		c.Title, c.TitleMsg = msgSandboxSignInTitle.Say(args)
		c.Summary, c.SummaryMsg = msgSandboxSignedIn.Say(args)
		if !signedIn {
			c.Status = health.Info
			c.Summary, c.SummaryMsg = msgSandboxSignedOut.Say(args)
			c.Explain, c.ExplainMsg = msgSandboxSignedOutExplain.Say(args)
			c.Fix = health.NewFix(msgSandboxSignInFix, nil).WithCommand("delta-agent container login " + kind + " --sandbox")
		}
		rep.Check(c)
	}
}
