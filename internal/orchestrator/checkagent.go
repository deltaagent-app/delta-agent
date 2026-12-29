package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/checkrun"
	"deltaagent.app/delta-agent/internal/model"
)

// With [agent_user] set, a project check runs as the agent account, where
// the task's agent runs. A check such as `make test` or `npm test` runs a
// Makefile or a package.json script the agent could just have written, and
// checks start on their own when a turn settles into review; as the server's
// user that would be the agent's code running with the operator's rights,
// with no human action (the same holds for [container]).
//
// A check starts through the sudo rule the run wrapper uses
// (`delta-agent agent-user setup` lets the operator run anything as the agent
// user, with SETENV), after the same workspace grant as a run
// (grantAgentWorkspace):
//
//	sudo -n -u <agent> -H --preserve-env=<terminal and locale names> --
//	    /bin/sh -lc 'cd "$1" && exec /bin/sh -c "$2"' platform-check <dir> <command>
//
// The agent's login shell gives it its own HOME and PATH, as its runs get.
// sudo itself is started with the terminal and locale variables and PATH
// only (agentCheckEnv), so neither DELTA_AGENT_TOKEN nor anything else of the
// server's environment (an API key, a connection value) reaches the account.
// A probe with the same sudo line and an empty command runs first: a rule
// that refuses, a login shell that fails or a directory the account cannot
// enter fails the check with that message, not as the command's exit status.
// A check that cannot start as the agent user never runs as the server's
// user instead.
//
// sudo starts in a session of its own (checkrun.SetSession): with no controlling
// terminal, nothing the check runs can open the server's terminal through
// /dev/tty, and a sudoers use_pty finds no terminal to put the command on.
//
// Stopping one is the hard part: the server's user cannot signal the
// account's processes. sudo, leading its own session and process group,
// keeps a command it runs without a pty in that group, but it relays
// SIGTERM to that one process only and cannot relay SIGKILL. So a timeout or
// a cancel runs kill as the agent user, through the same rule
// (checkrun.AgentStop): on sudo's process group and the group of every process
// below sudo (a test runner's browser started with setsid has its own), and
// of what an earlier pass found that still runs with the same start time
// (it left the tree when its parent died). After a normal exit
// what is left of sudo's group is killed the same way. Being the account's
// own processes, the check can escape that only as far as the agent itself
// could: its processes keep only the agent user's rights.
//
// A check of a runner's task runs as the runner's agent user the same way:
// the server resolves the account and grants the directory
// there (prepareAgentCheck with the runner as the machine), and the runner
// probes, runs and stops the sudo line with its own environment's terminal
// and locale variables and PATH (runner_checks.go).

const (
	// agentCheckProbeTimeout bounds the probe that proves sudo starts the
	// agent's login shell in the check's directory.
	agentCheckProbeTimeout = 30 * time.Second
	// agentCheckScript is what the agent's login shell runs: enter the
	// check's directory ($1) as the agent, then run the command ($2).
	agentCheckScript = `cd "$1" && exec /bin/sh -c "$2"`
)

// agentCheckProcess grants the agent user the check's directory and the
// repository's git directory, proves sudo starts a shell there as the agent,
// and returns the sudo command that runs the check's command as the agent
// user, with the stop that reaches the agent's processes
// (checkrun.AgentStop). Every failure is returned: the caller fails the
// check.
func (o *Orchestrator) agentCheckProcess(ctx context.Context, row model.CheckRun) (checkProcess, error) {
	id, dir, err := o.prepareAgentCheck(ctx, o.localHost(), row)
	if err != nil {
		return checkProcess{}, err
	}
	env := agentCheckEnv()
	if err := probeAgentCheck(ctx, id, agentCheckArgv(id, dir, ":"), env); err != nil {
		return checkProcess{}, err
	}
	stop := &checkrun.AgentStop{Sudo: id.Sudo, User: id.Name, Env: env, ProcRoot: agentProcRoot, Log: o.log}
	// sudo starts from /: the server's own working directory is not the
	// agent's to enter, and the shell changes into dir as the agent.
	return checkProcess{argv: agentCheckArgv(id, dir, row.Command), env: env, cwd: "/",
		signal: stop.Signal, session: true}, nil
}

// prepareAgentCheck resolves the agent user on the machine h (this one, or
// a runner) and grants it the check's directory and the
// repository's git directory there, as a run's start does
// (grantAgentWorkspace). It returns the account and the directory.
func (o *Orchestrator) prepareAgentCheck(ctx context.Context, h *host, row model.CheckRun) (*agentIdentity, string, error) {
	id, err := o.agentUserOn(ctx, h)
	if err != nil {
		return nil, "", err
	}
	if id == nil {
		return nil, "", errors.New("no agent user is configured")
	}
	dir := filepath.Clean(row.Dir)
	if !filepath.IsAbs(dir) {
		if h.remote() {
			return nil, "", fmt.Errorf("check directory %q is not an absolute path", row.Dir)
		}
		if dir, err = filepath.Abs(dir); err != nil {
			return nil, "", err
		}
	}
	if err := agentACLTools(ctx, h); err != nil {
		return nil, "", err
	}
	if err := o.grantAgentWorkspace(ctx, h, id, dir); err != nil {
		return nil, "", err
	}
	return id, dir, nil
}

// agentCheckArgv is the sudo command that runs command in dir as the agent
// user, through the agent's login shell.
func agentCheckArgv(id *agentIdentity, dir, command string) []string {
	return []string{id.Sudo, "-n", "-u", id.Name, "-H",
		"--preserve-env=" + strings.Join(agentKeepEnv, ","), "--",
		"/bin/sh", "-lc", agentCheckScript, "platform-check", dir, command}
}

// agentCheckEnvNames are the variables sudo runs with for a check: the
// terminal and locale variables (agentKeepEnv, which --preserve-env hands
// across) and PATH.
func agentCheckEnvNames() []string {
	return append([]string{"PATH"}, agentKeepEnv...)
}

// agentCheckEnv is the environment sudo runs with for a check: the variables
// of agentCheckEnvNames, from the server's own environment. Nothing else of
// the server's reaches sudo, so a looser sudoers env_keep cannot pass it on
// either.
func agentCheckEnv() []string { return checkrun.EnvironOnly(agentCheckEnvNames()...) }

// probeAgentCheck runs argv, a check's sudo line with an empty command, and
// returns sudo's or the shell's message when it fails.
func probeAgentCheck(ctx context.Context, id *agentIdentity, argv, env []string) error {
	ctx, cancel := context.WithTimeout(ctx, agentCheckProbeTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = "/"
	cmd.Env = env
	cmd.WaitDelay = checkWaitDelay
	checkrun.SetSession(cmd)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return fmt.Errorf("sudo -n -u %s did not start a shell within %s", id.Name, agentCheckProbeTimeout)
	}
	if msg := checkrun.ClipOutput(out); msg != "" {
		return fmt.Errorf("sudo -n -u %s: %v: %s", id.Name, err, msg)
	}
	return fmt.Errorf("sudo -n -u %s: %v", id.Name, err)
}
