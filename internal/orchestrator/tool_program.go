package orchestrator

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/checkrun"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/egress"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/mcp"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/sandbox"
)

// An MCP server that is a program runs on the server, in a sandbox of its own:
// it holds the connection's token, and the agent must not reach it. It has a
// home per project and connection, no workspace, and a gateway of its own that
// opens public hosts and those the project lists, without Delta Agent's API. In
// containers it runs in the instance's image: a project's own image comes from
// files its agents write. Where no sandbox starts, the connection is not
// available; the program never runs on the machine itself. Its memory is
// limited in both (containerLimits, tool_limit.go).

const (
	// toolGatewayPrefix starts the key of a program's gateway. With 16 more
	// characters it is as long as a run's id (containerGatewayRoot).
	toolGatewayPrefix = "mcp-"
	// toolContainerPrefix starts the name of a program's container. It is
	// one of the names the sweep takes for a check's.
	toolContainerPrefix = checkContainerPrefix + toolGatewayPrefix
	// maxToolPrograms bounds the programs of all runs.
	maxToolPrograms = 16
	// toolStopWait is what a program gets to end by itself, and then again to
	// end when it is told to.
	toolStopWait = 3 * time.Second
	// maxToolStderr bounds what is kept of a program's complaints.
	maxToolStderr = 2048
)

// toolProgramEnvRefused reports whether a variable would steer what starts the
// program, outside its sandbox.
func toolProgramEnvRefused(name string) bool {
	upper := strings.ToUpper(name)
	if slices.Contains([]string{"HOME", "PATH", "SHELL", "TMPDIR", "BASH_ENV", "ENV"}, upper) {
		return true
	}
	for _, prefix := range []string{"LD_", "DYLD_", "DOCKER_", "CONTAINER_", "CONTAINERS_", "PODMAN_", "BUILDAH_", "XDG_", "DBUS_", "GODEBUG", "GOTRACEBACK"} {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	return false
}

// toolCommand is a program ready to start.
type toolCommand struct {
	argv, env []string
	// limit is the program's scope in bubblewrap, nil for a container and with
	// limits switched off.
	limit *toolLimit
	// why is the reason that the kernel ended the program, nil when it did
	// not. It is asked once, before cleanup, with how the program ended and
	// whether Delta Agent had signalled it.
	why func(exit error, told bool) error
	// cleanup removes what it was started with, after it ended.
	cleanup func()
}

// toolProgram is an MCP server that is a program, as it runs.
type toolProgram struct {
	pipes mcp.Pipes
	// said is what it complained about so far.
	said func() string
	// limit is its scope in bubblewrap.
	limit *toolLimit
	// started is when.
	started time.Time
	// oom is why the kernel ended it, nil when it did not. It is known once
	// pipes.Stop returned.
	oom error
}

// startToolProgram starts an MCP server that is a program.
func (o *Orchestrator) startToolProgram(ctx context.Context, projectID string, c model.Connection, owner string) (*toolProgram, error) {
	names := slices.Sorted(maps.Keys(c.Env))
	for _, name := range names {
		if toolProgramEnvRefused(name) {
			return nil, fmt.Errorf("its variable %s cannot be set for a program in a sandbox", name)
		}
	}
	if !o.countProgram(1) {
		return nil, errors.New("too many MCP programs run on this server; try again later")
	}
	id := make([]byte, 8)
	_, _ = rand.Read(id)
	key := toolGatewayPrefix + hex.EncodeToString(id)
	undo := func() {
		o.closeGateway(key, true)
		o.countProgram(-1)
	}
	command, err := o.toolCommand(ctx, projectID, c, key, names)
	if err != nil {
		undo()
		return nil, err
	}
	end := func() {
		command.cleanup()
		undo()
	}
	cmd := exec.Command(command.argv[0], command.argv[1:]...)
	cmd.Env, cmd.Dir, cmd.WaitDelay = command.env, "/", toolStopWait
	checkrun.SetSession(cmd)
	tail := checkrun.NewTailBuffer(maxToolStderr)
	cmd.Stderr = tail
	in, err := cmd.StdinPipe()
	if err != nil {
		end()
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err == nil {
		err = startInLimit(cmd, command.limit)
	}
	if err != nil {
		end()
		return nil, fmt.Errorf("start the program: %w", err)
	}
	o.log.Debug("mcp program started", "connection", c.ID, "owner", owner, "pid", cmd.Process.Pid)
	p := &toolProgram{limit: command.limit, started: time.Now(), said: func() string {
		text, _ := tail.Result()
		return text
	}}
	p.pipes = mcp.Pipes{In: in, Out: out, Stop: sync.OnceValue(func() error {
		defer end()
		err, told := stopToolProgram(cmd)
		p.oom = command.why(err, told)
		return err
	})}
	return p, nil
}

// startInLimit starts cmd, whose launcher reports the scope it is in when it
// has one.
func startInLimit(cmd *exec.Cmd, l *toolLimit) error {
	if l == nil {
		return cmd.Start()
	}
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd.ExtraFiles = []*os.File{w}
	err = cmd.Start()
	_ = w.Close()
	if err != nil {
		_ = r.Close()
		return err
	}
	l.watch(r)
	return nil
}

// stopToolProgram waits for a program whose input was closed, and ends it when
// it stays. told reports whether it had to.
func stopToolProgram(cmd *exec.Cmd) (err error, told bool) {
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	for _, kill := range []bool{false, true} {
		select {
		case err := <-ended:
			return err, told
		case <-time.After(toolStopWait):
			checkrun.SignalGroup(cmd, kill)
			told = true
		}
	}
	return <-ended, told
}

// countProgram counts a program in or out, and refuses one too many.
func (o *Orchestrator) countProgram(n int) bool {
	g := &o.tools
	g.mu.Lock()
	defer g.mu.Unlock()
	if n > 0 && g.programs >= maxToolPrograms {
		return false
	}
	g.programs += n
	return true
}

// toolProgramHome is the home of a connection's program in a project.
func (o *Orchestrator) toolProgramHome(projectID string, c model.Connection) (string, error) {
	dataDir := strings.TrimSpace(o.conf().Storage.DataDir)
	project := cmp.Or(projectID, "unfiled")
	if dataDir == "" || !safePathPartRE.MatchString(project) || !safePathPartRE.MatchString(c.ID) {
		return "", errors.New("there is no folder for the program's files")
	}
	return filepath.Join(dataDir, "mcp", project, c.ID, "home"), nil
}

// toolCommand prepares the sandbox of a program. names are its variables, which
// travel by name: no value is in a command line or a file.
func (o *Orchestrator) toolCommand(ctx context.Context, projectID string, c model.Connection, key string, names []string) (*toolCommand, error) {
	home, err := o.toolProgramHome(projectID, c)
	if err != nil {
		return nil, err
	}
	policy, err := o.toolProgramPolicy(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if o.containerEnabled() {
		return o.toolContainer(ctx, c, home, key, policy, names)
	}
	return o.toolBox(ctx, c, home, key, policy, names)
}

// toolProgramPolicy lets a program reach public hosts and what the project
// lists.
func (o *Orchestrator) toolProgramPolicy(ctx context.Context, projectID string) (*egress.Policy, error) {
	hosts := o.conf().Container.Allow
	if projectID != "" {
		p, err := o.st.GetProject(ctx, projectID)
		if err != nil {
			return nil, fmt.Errorf("read the project's hosts: %w", err)
		}
		hosts = combineSandbox(o.conf(), p.SandboxSettings, nil).Hosts
	}
	listed, err := egress.ParseRules(hosts)
	if err != nil {
		return nil, fmt.Errorf("the project's hosts: %w", err)
	}
	policy := egress.NewSandboxPolicy(true, nil, listed)
	policy.Refusal = "an MCP server's own sandbox opens public hosts and those the project lists"
	return policy, nil
}

func (o *Orchestrator) toolBox(ctx context.Context, c model.Connection, home, key string, policy *egress.Policy, names []string) (*toolCommand, error) {
	if _, err := o.sandboxBubblewrap(ctx, ""); err != nil {
		return nil, err
	}
	box, err := o.newBox(ctx, home, "", nil, gitguard.TaskSpec{})
	if err != nil {
		return nil, err
	}
	program, err := o.boxProgram(ctx, &box, c.Command)
	if err != nil {
		return nil, fmt.Errorf("the program %s cannot run in its sandbox: %w", c.Command, err)
	}
	gw, err := o.openGateway(key, "", "", gatewayAllowlist, container.TransportSocket, false, policy, nil)
	if err != nil {
		return nil, fmt.Errorf("gateway: %w", err)
	}
	box.Gateway = gw.dir
	limit, err := o.prepareToolLimit(ctx, c, key)
	if err != nil {
		return nil, err
	}
	box.Limit = limit.box()
	argv, done, err := o.boxArgv(ctx, box, nil, append([]string{program.Path}, c.Args...)...)
	if err != nil {
		if limit != nil {
			limit.end()
		}
		return nil, err
	}
	env := append(checkrun.EnvironOnly(agentKeepEnv...), sandbox.EnvListVar+"="+strings.Join(names, ","))
	if limit != nil {
		argv, env = slices.Concat(limit.before, argv), append(env, limit.env...)
	}
	return &toolCommand{argv: argv, env: withValues(env, c.Env), limit: limit, why: limit.why, cleanup: func() {
		done()
		if limit != nil {
			limit.end()
		}
	}}, nil
}

func (o *Orchestrator) toolContainer(ctx context.Context, c model.Connection, home, key string, policy *egress.Policy, names []string) (*toolCommand, error) {
	cfg := o.conf()
	rt, err := o.containerRuntime(ctx)
	if err != nil {
		return nil, err
	}
	spec, err := o.baseOneShotSpec(ctx, rt, home, "")
	if err != nil {
		return nil, err
	}
	plan := o.containerDefaultPlan()
	if err := o.ensureContainerImage(ctx, "", "", &containerLaunch{Runtime: rt, Plan: plan}); err != nil {
		return nil, fmt.Errorf("container image: %w", err)
	}
	gw, err := o.openGateway(key, "", "", gatewayAllowlist, container.Transport(rt), false, policy, nil)
	if err != nil {
		return nil, fmt.Errorf("gateway: %w", err)
	}
	if err := o.ensureGatewayRelay(ctx, rt, gw); err != nil {
		return nil, fmt.Errorf("gateway: %w", err)
	}
	name := toolContainerPrefix + strings.TrimPrefix(key, toolGatewayPrefix)
	spec.Name, spec.Stdin, spec.Keep, spec.Network = name, true, true, container.NetworkNone
	spec.Labels = map[string]string{
		containerLabelInstance:    containerInstance(cfg.Storage.DataDir),
		"dev.platform.connection": c.ID,
	}
	spec.AgentGroups = plan.AgentGroups()
	spec.Mounts = append(spec.Mounts, o.gatewayMount(gw))
	spec.Env = slices.Concat(containerEnv(rt), names, container.ProxyEnv())
	spec.CPUs = cfg.Container.CPUs
	containerLimits(&spec, cfg.TaskScope)
	opts, err := container.RunOptions(rt, spec)
	if err != nil {
		return nil, err
	}
	argv := slices.Concat([]string{rt.Binary}, opts, []string{plan.Image}, container.RelayArgv(container.OOMGuardArgv(append([]string{c.Command}, c.Args...)...)...))
	o.trackCheckContainer(name)
	return &toolCommand{argv: argv, env: withValues(checkEnv(), c.Env),
		why: func(exit error, told bool) error { return o.containerToolWhy(rt, name, spec.Memory, exit, told) },
		cleanup: func() {
			if err := container.RemoveKept(context.Background(), rt, name); err != nil && !noSuchContainer(err) {
				o.log.Warn("mcp program: remove its container", "container", name, "err", err)
			}
			o.untrackCheckContainer(name)
		}}, nil
}

// withValues is env with values, which win.
func withValues(env []string, values map[string]string) []string {
	env = slices.DeleteFunc(slices.Clone(env), func(e string) bool {
		name, _, _ := strings.Cut(e, "=")
		_, ours := values[name]
		return ours
	})
	for name, v := range values {
		env = append(env, name+"="+v)
	}
	return env
}

// toolGatewayLive reports whether a program's gateway is open in this process.
// One that a previous process left serves nobody.
func (o *Orchestrator) toolGatewayLive(key string) bool {
	o.ctr.mu.Lock()
	defer o.ctr.mu.Unlock()
	return o.ctr.gateways[key] != nil
}
