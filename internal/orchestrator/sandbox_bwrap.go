package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/checkrun"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/sandbox"
	"deltaagent.app/delta-agent/internal/taskhome"
	"deltaagent.app/delta-agent/internal/transcript"
)

// A run's sandbox recipe is carried out by one of two engines. With
// [container] on it is the container engine (prepareContainerScope). Without
// it, on Linux, it is bubblewrap with the CLIs and tools this machine has:
// the wrapper on the pane's PATH starts Delta Agent's own launcher
// (sandbox.RunCommand) inside what bounds every run here (boundWrapper), and
// the launcher becomes bwrap. Where neither works the start fails; a run with
// a recipe never starts without one.
//
// Ending the pane ends bwrap, and with it everything in the sandbox
// (--die-with-parent and a process namespace of its own). What an ended run
// left in its scope is swept as for any other run.

// Seams for tests: bwrap's name or path, and Delta Agent's own program.
var (
	sandboxBwrap = "bwrap"
	sandboxSelf  = os.Executable
)

// errSandboxNoEngine refuses a start in a switched project on a machine that
// has no engine for it. The error around it says why and what to do.
var errSandboxNoEngine = errors.New("this project runs its tasks in the sandbox, which cannot start here")

func noSandboxEngine(why error, remedy string) error {
	return fmt.Errorf("%w: %w; %s, or have an admin switch the project's sandbox off", errSandboxNoEngine, why, remedy)
}

const switchContainersOn = "switch [container] on in the configuration"

// errSandboxRunnerEngine refuses a start on a runner without containers.
var errSandboxRunnerEngine = &RunnerUnsupportedError{Message: "this project runs its tasks in the sandbox, " +
	"which on a runner needs containers for now: switch [container] on in the server's configuration, " +
	"or start the task on the server itself"}

// sandboxBubblewrap is the bwrap that carries out recipes on the machine of
// runnerID, "" when that is the container engine's work. Any reason why
// neither can is an error.
func (o *Orchestrator) sandboxBubblewrap(ctx context.Context, runnerID string) (string, error) {
	cfg := o.conf()
	switch {
	case cfg.Container.Enabled:
		return "", nil
	case runnerID != "":
		return "", errSandboxRunnerEngine
	case cfg.AgentUser.Enabled():
		return "", noSandboxEngine(errors.New("agents run as another user ([agent_user] name), and bubblewrap cannot start as that user"),
			"take that name out of the configuration, or "+switchContainersOn)
	case runtime.GOOS != "linux":
		return "", noSandboxEngine(errors.New("bubblewrap runs on Linux only"), switchContainersOn)
	}
	bwrap, err := sandbox.Bubblewrap(ctx, sandboxBwrap)
	var unusable *sandbox.Unusable
	if errors.As(err, &unusable) {
		return "", noSandboxEngine(err, unusable.Remedy()+" (`delta-agent doctor` checks it), or "+switchContainersOn)
	}
	return bwrap, err
}

// errSandboxDirectBox refuses a direct network in bubblewrap. It could only
// share this machine's, where whatever listens on the loopback answers the
// agent, Delta Agent and its terminal host too.
var errSandboxDirectBox = errors.New("this project gives its tasks a direct network, which its sandbox has only in containers: " +
	"have an admin set the project's network to \"Through Delta Agent\", or " + switchContainersOn)

// holdRecipe leaves in r the limits this machine can hold for a run of task
// taskID in bubblewrap, and where those come from.
func (o *Orchestrator) holdRecipe(ctx context.Context, taskID string, r *model.SandboxRecipe) {
	r.Limits = o.heldLimits(ctx, taskID, r.Limits)
	if r.From == nil {
		return
	}
	from := *r.From
	if r.Limits.CPUs == "" {
		from.CPUs = ""
	}
	if r.Limits.MemoryMax == "" {
		from.Memory = ""
	}
	r.From = &from
}

// heldLimits are the limits of l that what bounds a run of task taskID here
// can hold: a recipe says what a run got, not what was asked for.
func (o *Orchestrator) heldLimits(ctx context.Context, taskID string, l model.SandboxLimits) model.SandboxLimits {
	bound := o.taskBoundOn(ctx, o.localHost(), taskID)
	if bound.kind != boundSystemd && bound.kind != boundCgroup {
		return model.SandboxLimits{}
	}
	if !boundHoldsCPUs(bound) {
		l.CPUs = ""
	}
	return l
}

// boundHoldsCPUs reports whether the cgroup controller for processors is
// there for the runs' cgroups.
func boundHoldsCPUs(b taskBound) bool {
	file := filepath.Join(b.cgroupDir, "cgroup.subtree_control")
	if b.kind == boundSystemd {
		uid := os.Getuid()
		file = filepath.Join(taskBoundCgroupRoot, "user.slice", fmt.Sprintf("user-%d.slice/user@%d.service", uid, uid), "cgroup.controllers")
	}
	raw, err := os.ReadFile(file)
	return err == nil && strings.Contains(" "+strings.TrimSpace(string(raw))+" ", " cpu ")
}

// boxLaunch is a run's bubblewrap sandbox.
type boxLaunch struct {
	Box     sandbox.Box
	Program sandbox.Program
	// Agent is the agent kind and Binary the name it is started by.
	Agent, Binary string
	Gateway       *runGateway
	// APIURL is Delta Agent's API as the agent reaches it.
	APIURL string
	Recipe *model.SandboxRecipe
}

// newBox is a sandbox with the workspace cwd as its working folder, or the
// agents' home with cwd "". A nil recipe gives the workspace read and write.
// home is the run's home, or "" for the one every container shares. own is the
// task whose agent starts in it, with a Git folder of its own; anything else
// that runs beside such a task gets the repository read-only. The caller adds
// the gateway, the program and what goes with the home.
func (o *Orchestrator) newBox(ctx context.Context, home, cwd string, recipe *model.SandboxRecipe, own gitguard.TaskSpec) (sandbox.Box, error) {
	if sandbox.Direct(recipe) {
		return sandbox.Box{}, errSandboxDirectBox
	}
	cfg := o.conf()
	dataDir, home := strings.TrimSpace(cfg.Storage.DataDir), cmp.Or(home, cfg.Container.Home)
	if dataDir == "" {
		return sandbox.Box{}, errors.New("no data directory")
	}
	self, err := sandboxSelf()
	if err != nil {
		return sandbox.Box{}, fmt.Errorf("find Delta Agent's own program: %w", err)
	}
	if err := o.refuseStateExposure("the sandbox's home", []string{home}); err != nil {
		return sandbox.Box{}, err
	}
	if err := container.EnsureHome(home); err != nil {
		return sandbox.Box{}, err
	}
	b := sandbox.Box{Home: home, Etc: taskhome.PasswdDir(home, filepath.Join(o.sandboxDir(), "etc")), Workdir: home, Self: self}
	for _, dir := range []string{o.sandboxDir(), b.Etc} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return sandbox.Box{}, err
		}
	}
	if err := sandbox.WriteEtc(b.Etc, home, false); err != nil {
		return sandbox.Box{}, err
	}
	if b.Tools, b.Dirs, err = sandbox.ToolFolders(cfg.Sandbox.ToolFolders); err != nil {
		return sandbox.Box{}, err
	}
	for _, m := range b.Tools {
		if err := o.refuseStateFolder(ctx, m.Source); err != nil {
			return sandbox.Box{}, err
		}
	}
	if cwd == "" {
		return b, nil
	}
	b.Workdir = filepath.Clean(cwd)
	if b.Mounts, err = o.containerMounts(ctx, b.Workdir, own); err != nil {
		return sandbox.Box{}, err
	}
	if own.Key == "" && o.guard.TaskIn(b.Workdir) {
		b.Mounts = sandbox.ReadOnlyGit(b.Mounts, b.Workdir)
	}
	if recipe != nil {
		if b.Mounts, err = sandbox.Mounts(recipe, b.Mounts, b.Workdir); err != nil {
			return sandbox.Box{}, err
		}
	}
	h := o.localHost()
	for _, m := range b.Mounts {
		// The server and the next launch run this program outside.
		if !m.ReadOnly && within(h.resolve(ctx, self), h.resolve(ctx, m.Source)) {
			return sandbox.Box{}, fmt.Errorf("the workspace %s holds the program this server runs from (%s): "+
				"an agent could change it; run the server from another folder or the task in a worktree", b.Workdir, self)
		}
	}
	return b, nil
}

// refuseStateFolder refuses a tool folder that holds Delta Agent's state or
// is part of it.
func (o *Orchestrator) refuseStateFolder(ctx context.Context, folder string) error {
	h := o.localHost()
	real := h.resolve(ctx, folder)
	for _, p := range o.statePaths() {
		if strings.TrimSpace(p) == "" {
			continue
		}
		if p = h.resolve(ctx, p); within(p, real) || within(real, p) {
			return fmt.Errorf("[sandbox] tool_folders: %s holds Delta Agent's own state (%s); take it out of the list", folder, p)
		}
	}
	return nil
}

// sandboxDir holds what boxes are started from.
func (o *Orchestrator) sandboxDir() string {
	return filepath.Join(o.conf().Storage.DataDir, "sandbox")
}

// boxEnv are the variables with a fixed value every box gets.
func boxEnv() []string {
	env := []string{
		"CLAUDE_CODE_TMPDIR=/var/tmp",
		// The CLI is the machine's own, and read-only here.
		"DISABLE_AUTOUPDATER=1",
	}
	if os.Getuid() == 0 {
		// Claude Code refuses Full auto to root outside a sandbox.
		env = append(env, "IS_SANDBOX=1")
	}
	return env
}

// prepareBoxScope writes the wrapper that starts run's agent in bubblewrap.
// Every failure is returned: the agent must not run on the host.
func (o *Orchestrator) prepareBoxScope(ctx context.Context, bwrap string, task model.Task, run model.Run) (*taskScope, error) {
	cfg, h, recipe := o.conf(), o.localHost(), run.Sandbox
	own, err := o.taskGitSpec(ctx, h, task, run)
	if err != nil {
		return nil, err
	}
	defer o.lockTaskGit(task.ID)()
	home, homeMounts, err := o.containerRunHome(ctx, h, task, run)
	if err != nil {
		return nil, err
	}
	box, err := o.newBox(ctx, home, workspaceCwd(task, run), recipe, own)
	if err != nil {
		return nil, err
	}
	// The home is the box's own; the sign-in and the person's files go with it.
	box.Mounts = append(box.Mounts, slices.DeleteFunc(homeMounts, func(m container.Mount) bool { return m.Source == home })...)
	box.NestedSandbox = o.runCLISandboxed(run)
	binary := o.agentBinary(run.AgentKind)
	name := filepath.Base(binary)
	if name == "" || name == "." || name == string(os.PathSeparator) {
		return nil, fmt.Errorf("agent binary %q has no name", binary)
	}
	program, err := o.boxProgram(ctx, &box, binary)
	if err != nil {
		return nil, err
	}
	gw, err := o.openRecipeGateway(task.ID, run.ID, recipe, container.TransportSocket)
	if err != nil {
		return nil, fmt.Errorf("gateway: %w", err)
	}
	box.Gateway = gw.dir

	dir := filepath.Join(strings.TrimSpace(cfg.Storage.DataDir), taskScopeRootName, fsSafe(task.ID), "bin")
	hidden := filepath.Join(dir, ".sandbox")
	if err := os.MkdirAll(hidden, 0o700); err != nil {
		return nil, fmt.Errorf("create wrapper directory: %w", err)
	}
	// bwrap runs under a link named after the agent, so the pane's foreground
	// process carries the agent's name.
	link := filepath.Join(hidden, name)
	if err := replaceSymlink(bwrap, link); err != nil {
		return nil, fmt.Errorf("link bubblewrap as %s: %w", name, err)
	}
	spec, err := box.Spec(link, agentKeepEnv, boxEnv(), []string{program.Path})
	if err != nil {
		return nil, err
	}
	specFile := filepath.Join(hidden, fsSafe(run.ID)+".json")
	if err := spec.Write(specFile); err != nil {
		return nil, fmt.Errorf("write the sandbox: %w", err)
	}

	bound := o.taskBoundOn(ctx, h, task.ID)
	ts := cfg.TaskScope
	ts.MemoryMax, ts.MemoryHigh, ts.MemorySwapMax = recipe.Limits.MemoryMax, recipe.Limits.MemoryHigh, recipe.Limits.SwapMax
	body, unit := o.boundWrapper(ctx, h, dir, task, run, wrapped{
		ts: ts, bound: bound, cpus: recipe.Limits.CPUs,
		target: shellQuote(box.Self) + " " + sandbox.CommandExec + " " + shellQuote(specFile),
		around: []string{bwrap, box.Self},
	})
	for _, wrapperName := range agentWrapperNames(run.AgentKind, binary, h.typesKind()) {
		if err := writeTaskScopeFile(filepath.Join(dir, wrapperName), body); err != nil {
			return nil, fmt.Errorf("install wrapper: %w", err)
		}
	}
	scope := &taskScope{Dir: dir, Binary: name, Bound: bound.kind, Box: &boxLaunch{
		Box: box, Program: program, Agent: run.AgentKind, Binary: name,
		Gateway: gw, APIURL: container.GatewayURL(), Recipe: recipe,
	}}
	if bound.kind == boundSystemd || bound.kind == boundCgroup {
		scope.Unit = unit
		o.markScope(ctx, h, task.ID, unit)
	}
	return scope, nil
}

// boxProgram finds an agent's CLI on this machine and shows it in the box.
func (o *Orchestrator) boxProgram(ctx context.Context, box *sandbox.Box, binary string) (sandbox.Program, error) {
	path, err := o.localHost().lookAgentBinary(ctx, binary)
	if err == nil {
		path, err = filepath.Abs(path)
	}
	if err != nil {
		return sandbox.Program{}, fmt.Errorf("find the agent's CLI %s on this machine: %w", binary, err)
	}
	program, err := sandbox.FindProgram(path)
	if err != nil {
		return sandbox.Program{}, fmt.Errorf("the agent's CLI %s: %w", path, err)
	}
	for _, m := range program.Mounts {
		if err := o.refuseStateExposure("the agent's CLI", []string{m.Source}); err != nil {
			return sandbox.Program{}, err
		}
	}
	box.Tools = append(box.Tools, program.Mounts...)
	box.Dirs = append(program.Dirs, box.Dirs...)
	return program, nil
}

// boxProbeTimeout bounds each command ensureBox runs.
const boxProbeTimeout = 30 * time.Second

// boxNestedProbe checks what Claude Code's own sandbox needs.
const boxNestedProbe = `for t in bwrap socat; do
  command -v "$t" >/dev/null 2>&1 || { echo "$t is not installed on this machine" >&2; exit 1; }
done
exec bwrap --unshare-all --die-with-parent --ro-bind / / --proc /proc --dev /dev true`

// ensureBox proves, before the agent is typed, that the run's sandbox starts:
// with the run's own folders, its gateway answering and the CLI there, and
// with the CLI's own command sandbox when this mode uses one.
func (o *Orchestrator) ensureBox(ctx context.Context, l *boxLaunch) error {
	if l == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, boxProbeTimeout)
	defer cancel()
	// The command starts only once the relay reached the gateway.
	if _, err := o.runBox(ctx, l.Box, nil, "/bin/sh", "-c", `[ -x "$1" ] || { echo "$1 is not there" >&2; exit 1; }`, "sh", l.Program.Path); err != nil {
		return err
	}
	if !l.Box.NestedSandbox {
		return nil
	}
	argv := []string{"/bin/sh", "-c", boxNestedProbe}
	if l.Agent == transcript.AgentCodex {
		argv = []string{l.Program.Path, "sandbox", "--", "true"}
	}
	if _, err := o.runBox(ctx, l.Box, nil, argv...); err != nil {
		label := l.Agent
		if spec, ok := agentSpecFor(l.Agent); ok {
			label = spec.Label
		}
		if sandbox.AppArmorRestricts() && strings.Contains(err.Error(), "bwrap: ") {
			// What bwrap says here blames the kernel's settings, and following
			// it would open the whole machine.
			return fmt.Errorf("%s runs its commands in its own sandbox in this permission mode, "+
				"and AppArmor on this machine lets no sandbox start inside the task's; modes that work here: %s",
				label, strings.Join(modesWithoutCLISandbox(l.Agent), ", "))
		}
		return fmt.Errorf("%s runs its commands in its own sandbox in this permission mode, "+
			"and that one cannot start inside the task's: %w", label, err)
	}
	return nil
}

// modesWithoutCLISandbox names the modes in which the CLI of kind starts no
// sandbox of its own, whatever its own settings say.
func modesWithoutCLISandbox(kind string) []string {
	var names []string
	for _, mode := range []string{model.PermissionReadOnly, model.PermissionAsk, model.PermissionEdit, model.PermissionFull} {
		if !cliSandboxed(kind, mode) {
			names = append(names, permissionLabel(mode))
		}
	}
	return names
}

// boxArgv writes what starts command in box and returns the command line of
// the launcher, and what removes the file again. env ("NAME=value") is set on
// top of boxEnv.
func (o *Orchestrator) boxArgv(ctx context.Context, box sandbox.Box, env []string, command ...string) (argv []string, done func(), err error) {
	bwrap, err := o.sandboxBubblewrap(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	if bwrap == "" {
		return nil, nil, errors.New("containers are on")
	}
	spec, err := box.Spec(bwrap, agentKeepEnv, append(boxEnv(), env...), command)
	if err != nil {
		return nil, nil, err
	}
	f, err := os.CreateTemp(o.sandboxDir(), "run-*.json")
	if err != nil {
		return nil, nil, err
	}
	done = func() { _ = os.Remove(f.Name()) }
	if err := errors.Join(f.Close(), spec.Write(f.Name())); err != nil {
		done()
		return nil, nil, err
	}
	return []string{box.Self, sandbox.CommandExec, f.Name()}, done, nil
}

// runBox runs command in box and returns its stdout. What it says on stderr
// is in the error.
func (o *Orchestrator) runBox(ctx context.Context, box sandbox.Box, env []string, command ...string) ([]byte, error) {
	argv, done, err := o.boxArgv(ctx, box, env, command...)
	if err != nil {
		return nil, err
	}
	defer done()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = checkrun.EnvironOnly(agentKeepEnv...)
	cmd.WaitDelay = checkWaitDelay
	checkrun.SetSession(cmd)
	out, err := cmd.Output()
	if err == nil {
		return out, nil
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("the sandbox did not finish: %w", ctx.Err())
	}
	said := out
	var exit *exec.ExitError
	if errors.As(err, &exit) && len(exit.Stderr) > 0 {
		said = exit.Stderr
	}
	if msg := truncate(strings.TrimSpace(string(said)), 300); msg != "" {
		return nil, fmt.Errorf("%w: %s", err, msg)
	}
	return nil, err
}

// runInBox runs argv, a command of an agent's CLI whose first word is the
// CLI's name, in the sandbox of run: in the workspace dir, or in the home with
// "". It has the run's folders, hosts and home, and the variables in env.
func (o *Orchestrator) runInBox(ctx context.Context, run model.Run, dir, binary string, env []string, argv func(bin string) []string) ([]byte, error) {
	box, err := o.newBox(ctx, o.runHome(run), dir, run.Sandbox, gitguard.TaskSpec{})
	if err != nil {
		return nil, err
	}
	program, err := o.boxProgram(ctx, &box, binary)
	if err != nil {
		return nil, err
	}
	gw, err := o.openRecipeGateway(run.TaskID, run.ID, run.Sandbox, container.TransportSocket)
	if err != nil {
		return nil, fmt.Errorf("gateway: %w", err)
	}
	box.Gateway = gw.dir
	return o.runBox(ctx, box, env, argv(program.Path)...)
}

// runsInBox reports whether run's agent is in a bubblewrap sandbox here.
func (o *Orchestrator) runsInBox(run model.Run) bool {
	return o.localHost().forRun(run).box != nil && run.RunnerID == ""
}

// boxCheckProcess starts a check in the sandbox its task's run had. The code
// it runs is the agent's, which the sandbox kept from the host.
func (o *Orchestrator) boxCheckProcess(ctx context.Context, row model.CheckRun) (checkProcess, error) {
	home, err := o.checkHome(ctx, o.localHost(), row)
	if err != nil {
		return checkProcess{}, err
	}
	box, err := o.newBox(ctx, home, row.Dir, nil, gitguard.TaskSpec{})
	if err != nil {
		return checkProcess{}, err
	}
	gw, err := o.sharedGateway(container.TransportSocket)
	if err != nil {
		return checkProcess{}, fmt.Errorf("gateway: %w", err)
	}
	box.Gateway = gw.dir
	argv, done, err := o.boxArgv(ctx, box, nil, "/bin/sh", "-c", row.Command)
	if err != nil {
		return checkProcess{}, err
	}
	return checkProcess{argv: argv, env: checkrun.EnvironOnly(agentCheckEnvNames()...), cwd: "/", cleanup: done, session: true}, nil
}

// checkRunOf is the run a check is about, nil for none.
func (o *Orchestrator) checkRunOf(ctx context.Context, row model.CheckRun) (*model.Run, error) {
	if row.RunID != "" {
		return o.st.GetRun(ctx, row.RunID)
	}
	return o.st.LatestRun(ctx, row.TaskID)
}

// sharedHomes are the machine h as its Claude runs see it, once per home that
// several tasks can have there.
func (o *Orchestrator) sharedHomes(h *host) []*host {
	homes := []*host{h}
	// Runs from before agents had homes of their own.
	if boxed := h.forRun(model.Run{Sandbox: &model.SandboxRecipe{}}); boxed.box != nil {
		homes = append(homes, boxed)
	}
	return append(homes, h.forRun(model.Run{AgentKind: transcript.AgentClaude,
		Sandbox: &model.SandboxRecipe{Mounts: sandboxHome{}.mounts()}}))
}

// transcriptsOf reads the logs of run from the home its agent had.
func (o *Orchestrator) transcriptsOf(run model.Run) *transcript.Registry {
	return o.tr.At(o.runHome(run))
}

// claudeRunReadDir is claudeReadConfigDir for run.
func (o *Orchestrator) claudeRunReadDir(run model.Run, configDir string) string {
	if home := o.runHome(run); home != "" {
		return filepath.Join(home, ".claude")
	}
	return o.claudeReadConfigDir(configDir)
}
