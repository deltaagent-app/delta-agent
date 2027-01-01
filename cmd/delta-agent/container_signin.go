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
	"deltaagent.app/delta-agent/internal/taskhome"
)

// sandboxLoginRefusal says why an agent is not signed in with --sandbox, ""
// for one that is.
func sandboxLoginRefusal(dataDir, kind string) string {
	if taskhome.SignInDir(dataDir, kind) != "" {
		return ""
	}
	switch kind {
	case "claude":
		return "Claude Code replaces its sign-in file when it renews it, so tasks cannot share one: " +
			"store the account's sign-in in Delta Agent (Settings › Subscriptions › Advanced), and its sandboxed tasks get homes of their own"
	case "opencode":
		return "OpenCode keeps its sign-ins in the same database as its conversations, so its sandboxed tasks use the home every container shares: " +
			"run `delta-agent container login opencode`"
	}
	return kind + "'s sandboxed tasks use the home every container shares: run `delta-agent container login " + kind + "`"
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
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		err := cmd.Run()
		var exit *exec.ExitError
		switch {
		case errors.As(err, &exit):
			return max(exit.ExitCode(), 1)
		case err != nil:
			fmt.Fprintf(os.Stderr, "delta-agent container: start %s on this machine: %v\n", kind, err)
			return 1
		}
		return 0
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
		"In a project with the sandbox on, {agent} signs in from a folder of its own, not from the container home. Its tasks there do not start without a sign-in. Nothing is wrong if you use {agent} only in other projects.",
		"Settings › Health: what the missing sign-in means. {agent} is an agent CLI's name.")
	msgSandboxSignInFix = i18n.Define("server.health.container.sandboxSignIn.fix", "Sign it in for the sandbox",
		"Settings › Health: a fix; the command is shown beside it.")
)

// checkSandboxSignIns reports, once a project has the sandbox on, the agents
// that sign in from a folder of their own there.
func checkSandboxSignIns(ctx context.Context, cfg config.Config, rep health.Reporter) {
	projects, err := storedProjects(ctx, cfg)
	if err != nil || !slices.ContainsFunc(projects, func(p model.Project) bool { return p.Sandbox }) {
		// An unreadable database has a check of its own.
		return
	}
	for _, kind := range cfg.AgentKinds() {
		signedIn, ok := taskhome.SignedIn(cfg.Storage.DataDir, kind)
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
