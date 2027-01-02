package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"

	deltaagent "deltaagent.app/delta-agent"
	"deltaagent.app/delta-agent/internal/config"
)

const (
	// defaultAgentUser is the account setup creates when neither --agent nor
	// [agent_user] names one.
	defaultAgentUser = "delta-agent-runner"
	// agentUserSetupCommand is the fix doctor prints.
	agentUserSetupCommand = "delta-agent agent-user setup"
)

const agentUserUsage = `Usage:
  delta-agent agent-user setup [--agent NAME] [--view DIR] [--disable-interop] [--dry-run]
                               create the separate account agents run as, its sudo
                               rule and the view of its home (on WSL, also what
                               keeps it away from Windows); safe to run again
  delta-agent agent-user login [--account A]
                               sign Claude Code in as that account; with --account,
                               one added Claude account (its name or id) in a
                               folder of its own in that account's home
  delta-agent agent-user remove [--agent NAME] [--view DIR] [--dry-run]
                               undo it: the services, the view, the sudo rule, and
                               the account with its home

Run it as yourself, not with sudo: it asks for your password through sudo where
it needs root. Linux only.

Flags:
  --agent NAME        the account (default [agent_user] name, else delta-agent-runner)
  --view DIR          where the server reads its home (default [agent_user] home_view,
                      else <data dir>/agent-home)
  --disable-interop   on WSL, turn Windows interop off for everyone
  --dry-run           print what it would change, change nothing
  --config PATH       configuration file (default ~/.config/delta-agent/config.toml)
`

// runAgentUser is `delta-agent agent-user`.
func runAgentUser(args []string) {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Print(agentUserUsage)
		return
	}
	if args[0] == "login" {
		os.Exit(runAgentUserLogin(args[1:]))
	}
	scriptArgs, err := agentUserScriptArgs(args, hostOS, os.Geteuid())
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "delta-agent agent-user: %v\n", err)
		os.Exit(2)
	}
	sudo, err := exec.LookPath("sudo")
	if err != nil {
		fmt.Fprintln(os.Stderr, "delta-agent agent-user: sudo not found; install it first")
		os.Exit(1)
	}
	// Ctrl-C reaches sudo through the terminal; wait for it to end.
	signal.Notify(make(chan os.Signal, 1), os.Interrupt)
	cmd := exec.Command(sudo, agentUserSudoArgs(scriptArgs)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() > 0 {
			os.Exit(exit.ExitCode())
		}
		fmt.Fprintf(os.Stderr, "delta-agent agent-user: %v\n", err)
		os.Exit(1)
	}
}

// runAgentUserLogin starts Claude Code as the agent user, to sign it in there,
// and returns the exit code. The sudo rule setup made for the runs allows it.
func runAgentUserLogin(args []string) int {
	fs := flag.NewFlagSet("agent-user login", flag.ExitOnError)
	fs.Usage = func() { fmt.Fprint(fs.Output(), agentUserUsage) }
	accountArg := fs.String("account", "", "an added Claude account's name or id")
	file := fs.String("config", "", "configuration file")
	_ = fs.Parse(args)
	fail := func(err error) int {
		fmt.Fprintf(os.Stderr, "delta-agent agent-user: %v\n", err)
		return 1
	}
	if fs.NArg() != 0 {
		return fail(errors.New("login takes no arguments, only flags"))
	}
	cfg, err := config.Load(*file)
	if err != nil {
		return fail(fmt.Errorf("config: %w", err))
	}
	if !cfg.AgentUser.Enabled() {
		return fail(errors.New("no [agent_user] is configured; run delta-agent agent-user setup first"))
	}
	account, err := claudeAccountRef(context.Background(), cfg, *accountArg)
	if err != nil {
		return fail(err)
	}
	sudo, err := exec.LookPath("sudo")
	if err != nil {
		return fail(errors.New("sudo not found"))
	}
	fmt.Println("Claude Code starts as " + strings.TrimSpace(cfg.AgentUser.Name) + ". Sign in when it asks, then leave it with /exit.")
	signal.Notify(make(chan os.Signal, 1), os.Interrupt)
	cmd := exec.Command(sudo, agentUserLoginArgs(strings.TrimSpace(cfg.AgentUser.Name), account)...)
	// The account may not read the folder this runs in.
	cmd.Dir = "/"
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() > 0 {
			return exit.ExitCode()
		}
		return fail(err)
	}
	return 0
}

// agentUserLoginArgs are sudo's arguments: Claude Code in the account's own
// home, or in an added Claude account's folder there.
func agentUserLoginArgs(user, account string) []string {
	argv := []string{"/bin/sh", "-lc", "cd && exec claude"}
	if account != "" {
		argv = claudeAccountLoginArgs(account)
	}
	return append([]string{"-u", user, "-H", "--"}, argv...)
}

// agentUserSudoArgs hands root the embedded script as an argument: a file
// could be changed while sudo waits for the password, and on stdin the
// script's own commands could read it.
func agentUserSudoArgs(scriptArgs []string) []string {
	return append([]string{"--", "bash", "-c", deltaagent.AgentUserScript, "delta-agent agent-user"}, scriptArgs...)
}

// agentUserScriptArgs turns the command line into the script's arguments. The
// configuration is read here, as the operator, so root never runs this
// program, which often sits in a folder the operator's processes can write.
func agentUserScriptArgs(args []string, goos string, euid int) ([]string, error) {
	sub := args[0]
	if sub != "setup" && sub != "remove" {
		return nil, fmt.Errorf("unknown command %q (setup, login or remove)", sub)
	}
	fs := flag.NewFlagSet("agent-user "+sub, flag.ContinueOnError)
	fs.Usage = func() { fmt.Fprint(fs.Output(), agentUserUsage) }
	agent := fs.String("agent", "", "the account agents run as")
	view := fs.String("view", "", "where the server reads its home")
	dry := fs.Bool("dry-run", false, "print what it would change")
	file := fs.String("config", "", "configuration file")
	interop := false
	if sub == "setup" {
		fs.BoolVar(&interop, "disable-interop", false, "turn WSL interop off for everyone")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return nil, err
	}
	if fs.NArg() != 0 {
		return nil, fmt.Errorf("%s takes no arguments, only flags", sub)
	}
	if goos != "linux" {
		return nil, errors.New("a separate agent user needs Linux; use [container] isolation here")
	}
	if euid == 0 {
		return nil, errors.New("run it as the account that runs Delta Agent, without sudo: it asks for sudo itself")
	}

	out := []string{}
	if sub == "remove" {
		out = append(out, "--remove")
	}
	// After an uninstall there is no configuration left to read, so a removal
	// that names both does without it.
	if sub == "setup" || *agent == "" || *view == "" {
		if *file == "" {
			p, err := config.DefaultPath()
			if err != nil {
				return nil, err
			}
			*file = p
		}
		cfg, err := config.LoadReadOnly(*file)
		if err != nil {
			if sub == "remove" {
				return nil, fmt.Errorf("%w (or name the account and its view: --agent NAME --view DIR)", err)
			}
			return nil, err
		}
		if *agent == "" {
			*agent = cfg.AgentUser.Name
		}
		if *agent == "" {
			*agent = defaultAgentUser
		}
		if *view == "" {
			*view = agentUserView(cfg)
		}
		out = append(out, "--config", config.Expand(*file), "--data-dir", cfg.Storage.DataDir)
	}
	abs, err := filepath.Abs(config.Expand(*view))
	if err != nil {
		return nil, err
	}
	out = append(out, "--agent", *agent, "--view", abs)
	if interop {
		out = append(out, "--disable-interop")
	}
	if *dry {
		out = append(out, "--dry-run")
	}
	return out, nil
}

// agentUserView is where the server reads the agent user's home.
func agentUserView(cfg config.Config) string {
	if cfg.AgentUser.HomeView != "" {
		return cfg.AgentUser.HomeView
	}
	return filepath.Join(cfg.Storage.DataDir, "agent-home")
}
