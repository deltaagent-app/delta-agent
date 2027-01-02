package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/homefs"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/taskhome"
)

// A run's launch is prepared on the machine its agent runs on:
// the wrapper that gives it a task memory scope, an agent user or a
// container, its MCP configuration files, the agent user's grants, an
// OpenCode session made before the start, the records Claude's tool hook
// writes. host is that machine: this server's own (localHost), or a remote
// runner, where each operation goes through the runner's machine
// operations (runnerapi/sys.go). The code that decides what a launch needs
// is the same for both; only where its files and commands land differs.
//
// What the server's configuration decides (memory limits, the agent user's
// name, container isolation and its network) holds on every machine. Paths
// that name the server's data directory (the default home view and
// container home) name the runner's own data directory on a runner
// (host.rebase).

// host is one machine a run's agent may run on.
type host struct {
	o *Orchestrator
	// rc is the runner, nil for this machine.
	rc *runnerConn
	// home is the home of the run a launch is prepared for when its task has
	// one of its own (forRun), a path on the machine; "" for the home all
	// tasks share.
	home string
	// box is the run whose bubblewrap sandbox the agent's home and CLI are
	// in, or nil (forRun).
	box *model.Run
	// sandboxed is the run with a sandbox recipe that the launch is for, or
	// nil (forRun): a command beside its agent gets that recipe too.
	sandboxed *model.Run
}

// localHost is this machine.
func (o *Orchestrator) localHost() *host { return &host{o: o} }

// thisMachine is this machine for code without an orchestrator at hand
// (the ACL helpers): it runs commands and stats files, and knows no data
// directory.
var thisMachine = &host{}

// hostFor is the machine a task on runnerID runs on. A runner must be
// connected and serve the machine operations.
func (o *Orchestrator) hostFor(runnerID string) (*host, error) {
	if runnerID == "" {
		return o.localHost(), nil
	}
	rc, err := o.runnerFor(runnerID)
	if err != nil {
		return nil, err
	}
	if rc.facts == nil {
		return nil, runnerUnsupported(fmt.Sprintf("this server's task launch on an older runner (%s): update the runner",
			strings.TrimSpace(rc.hello.Version)))
	}
	return &host{o: o, rc: rc}, nil
}

// remote reports a runner.
func (h *host) remote() bool { return h.rc != nil }

// typesKind reports whether the machine's terminal runtime types an agent's
// kind rather than the command in agent.start's binary field: herdr does (the
// kind's canonical executable), while the built-in host types Binary.
func (h *host) typesKind() bool {
	if h == nil {
		return false
	}
	if h.rc != nil {
		return h.rc.hello.Backend == config.BackendHerdr
	}
	return h.o != nil && !h.o.conf().Runtime.Direct()
}

// runnerID is the runner's id, "" for this machine.
func (h *host) runnerID() string {
	if h.rc == nil {
		return ""
	}
	return h.rc.id
}

// goos is the machine's operating system.
func (h *host) goos() string {
	if h.rc != nil {
		return h.rc.facts.OS
	}
	return runtime.GOOS
}

// dataDir is the machine's Delta Agent data directory: the server's, or the
// runner's own.
func (h *host) dataDir() string {
	if h.rc != nil {
		return h.rc.facts.DataDir
	}
	if h.o == nil {
		return ""
	}
	return strings.TrimSpace(h.o.conf().Storage.DataDir)
}

// stateDir is where the machine keeps Delta Agent's private files (the MCP
// configuration and tool hook records of runs without a separate home).
func (h *host) stateDir() string {
	if h.rc != nil {
		return h.rc.facts.DataDir
	}
	if h.o == nil {
		return ""
	}
	return h.o.stateDir()
}

// homeDir is the machine's home of the user Delta Agent runs as.
func (h *host) homeDir() (string, error) {
	if h.rc != nil {
		if h.rc.facts.Home == "" {
			return "", errors.New("the runner did not say where its home is")
		}
		return h.rc.facts.Home, nil
	}
	return os.UserHomeDir()
}

// getenv is a variable of the machine's environment: the server's own, or
// the runner's (runnerapi.FactsEnv).
func (h *host) getenv(name string) string {
	if h.rc != nil {
		return h.rc.facts.Env[name]
	}
	return os.Getenv(name)
}

// uid and gid are the ids Delta Agent runs as on the machine.
func (h *host) uid() int {
	if h.rc != nil {
		return h.rc.facts.UID
	}
	return os.Getuid()
}

func (h *host) gid() int {
	if h.rc != nil {
		return h.rc.facts.GID
	}
	return os.Getgid()
}

// rebase maps a path of the server's configuration onto the machine: on a
// runner, a path under the server's data directory is the same path under
// the runner's, then one under the server's home the same path under the
// runner's home (a container home in ~); any other path is taken as it is.
func (h *host) rebase(path string) string {
	if h.rc == nil || path == "" {
		return path
	}
	if server := strings.TrimSpace(h.o.conf().Storage.DataDir); server != "" && within(path, server) {
		if rel, err := filepath.Rel(server, path); err == nil {
			return filepath.Join(h.rc.facts.DataDir, rel)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && h.rc.facts.Home != "" && within(path, home) {
		if rel, err := filepath.Rel(home, path); err == nil {
			return filepath.Join(h.rc.facts.Home, rel)
		}
	}
	return path
}

// readHome is the home the agent's own files are read and written in, as
// Delta Agent reaches it on the machine: the run's in the sandbox (forRun),
// else the container home or the agent user's view, "" when agents run in the
// home of the user Delta Agent runs as.
func (h *host) readHome() string {
	switch {
	case h.home != "":
		return h.home
	case h.box != nil:
		return h.o.conf().Container.Home
	}
	return h.rebase(h.o.agentReadHome())
}

// forRun is the machine h as run's agent sees it: with the home its recipe
// gives it, the task's own or its agent's, and with the CLI in the sandbox when
// bubblewrap carries the recipe out. A nil h stays nil.
func (h *host) forRun(run model.Run) *host {
	if h == nil || run.Sandbox == nil {
		return h
	}
	out := *h
	out.home, out.box = taskhome.For(h.dataDir(), run.TaskID, run.AgentKind, run.Sandbox), nil
	out.sandboxed = &run
	if !h.remote() && !h.o.containerEnabled() {
		out.box = &run
	}
	return &out
}

// hasHomeOf reports whether the home of h, when that is one of the sandbox, is
// the one run has.
func (h *host) hasHomeOf(run model.Run) bool {
	return h.home == "" || run.Sandbox != nil && h.forRun(run).home == h.home
}

// runHome is where this machine's server reads the files of run's agent: the
// task's own home or its agent's, else the one its sandbox had, also once the
// configuration no longer has that sandbox's engine, else agentReadHome.
func (o *Orchestrator) runHome(run model.Run) string {
	if run.RunnerID != "" {
		return o.agentReadHome()
	}
	return o.localHost().forRun(run).readHome()
}

// call runs a machine operation on the runner, bounded by limit.
func (h *host) call(ctx context.Context, limit time.Duration, path string, req, resp any) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := h.rc.callWithin(ctx, limit, path, req, resp); err != nil {
		return fmt.Errorf("on runner %s: %w", h.o.runnerName(context.WithoutCancel(ctx), h.rc.id), err)
	}
	return nil
}

// hostCmd is one command run on a machine, without a shell.
type hostCmd struct {
	argv    []string
	dir     string
	env     []string // added to the machine's environment, "NAME=value"
	stdin   []byte
	timeout time.Duration
}

// hostCmdSlack is what a runner call waits beyond its command's own bound.
const hostCmdSlack = 15 * time.Second

// run runs c on the machine and returns its stdout and stderr. A command
// that fails is an *exec.ExitError here and a *runnerapi.ExecError on a
// runner; both say why.
func (h *host) run(ctx context.Context, c hostCmd) (stdout, stderr []byte, err error) {
	if len(c.argv) == 0 {
		return nil, nil, errors.New("no command")
	}
	timeout := c.timeout
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	if h.rc != nil {
		var out runnerapi.ExecResponse
		req := runnerapi.ExecRequest{Argv: c.argv, Dir: c.dir, Env: c.env, Stdin: c.stdin, TimeoutMS: timeout.Milliseconds()}
		if err := h.call(ctx, timeout+hostCmdSlack, runnerapi.PathSysExec, req, &out); err != nil {
			return nil, nil, err
		}
		return out.Stdout, out.Stderr, out.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.argv[0], c.argv[1:]...)
	cmd.Dir = c.dir
	if len(c.env) > 0 {
		cmd.Env = append(os.Environ(), c.env...)
	}
	if len(c.stdin) > 0 {
		cmd.Stdin = bytes.NewReader(c.stdin)
	}
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	cmd.WaitDelay = checkWaitDelay
	err = cmd.Run()
	return o.Bytes(), e.Bytes(), err
}

// combined runs name with args and returns stdout and stderr together, like
// agentCommand, which it is on this machine.
func (h *host) combined(ctx context.Context, name string, args ...string) ([]byte, error) {
	if h.rc == nil {
		return agentCommand(ctx, name, args...)
	}
	timeout := 2 * time.Minute
	if dl, ok := ctx.Deadline(); ok {
		timeout = max(time.Until(dl), time.Second)
	}
	stdout, stderr, err := h.run(ctx, hostCmd{argv: append([]string{name}, args...), timeout: timeout})
	return append(stdout, stderr...), err
}

// hostStat is a path's state on a machine.
type hostStat struct {
	exists bool
	mode   fs.FileMode
	dev    uint64
	// uid and gid are the owner when owned.
	uid, gid int
	owned    bool
	resolved string
}

func (s hostStat) isDir() bool     { return s.exists && s.mode.IsDir() }
func (s hostStat) isRegular() bool { return s.exists && s.mode.IsRegular() }

// stat stats path, following links. A path that does not exist is no
// error.
func (h *host) stat(ctx context.Context, path string) (hostStat, error) {
	if h.rc != nil {
		var out runnerapi.StatResponse
		if err := h.call(ctx, runnerCallTimeout, runnerapi.PathSysStat, runnerapi.StatRequest{Path: path}, &out); err != nil {
			return hostStat{}, err
		}
		return hostStat{exists: out.Exists, mode: out.FileMode(), dev: out.Dev,
			uid: out.UID, gid: out.GID, owned: out.Owned, resolved: out.Resolved}, nil
	}
	info, err := homefs.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return hostStat{}, nil
	}
	if err != nil {
		return hostStat{}, err
	}
	st := hostStat{exists: true, mode: info.Mode(), dev: deviceOf(info)}
	st.uid, st.gid, st.owned = fileOwner(info)
	if resolved, err := homefs.EvalSymlinks(path); err == nil {
		st.resolved = resolved
	}
	return st, nil
}

// isDir reports a folder; an error to stat it is not one.
func (h *host) isDir(ctx context.Context, path string) bool {
	st, err := h.stat(ctx, path)
	return err == nil && st.isDir()
}

// resolve is path with its links resolved, path itself when that fails.
func (h *host) resolve(ctx context.Context, path string) string {
	if h.rc == nil {
		return resolvePath(path)
	}
	if st, err := h.stat(ctx, path); err == nil && st.resolved != "" {
		return st.resolved
	}
	return filepath.Clean(path)
}

// mkdirAll makes a folder and the missing ones above it.
func (h *host) mkdirAll(ctx context.Context, path string, perm fs.FileMode) error {
	if h.rc != nil {
		return h.call(ctx, runnerCallTimeout, runnerapi.PathSysMkdir, runnerapi.MkdirRequest{Path: path, Mode: uint32(perm)}, nil)
	}
	return homefs.MkdirAll(path, perm)
}

// writeFile replaces path atomically with data at perm, making its folder
// (owner-only) when it is missing.
func (h *host) writeFile(ctx context.Context, path string, data []byte, perm fs.FileMode) error {
	if h.rc != nil {
		return h.call(ctx, runnerCallTimeout, runnerapi.PathSysWrite, runnerapi.WriteRequest{
			Path: path, Data: data, Mode: uint32(perm), DirMode: 0o700,
		}, nil)
	}
	if err := homefs.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return homefs.WriteFile(path, data, perm)
}

// errHostTooLarge is a file larger than a read allows.
var errHostTooLarge = errors.New("file too large")

// readFile reads a file of at most max bytes. A missing file is
// fs.ErrNotExist on either machine.
func (h *host) readFile(ctx context.Context, path string, max int64) ([]byte, error) {
	if h.rc != nil {
		var out runnerapi.FileReadResponse
		err := h.call(ctx, runnerCallTimeout, runnerapi.PathSysRead, runnerapi.ReadRequest{Path: path, Max: max}, &out)
		switch {
		case runnerapi.IsCode(err, runnerapi.CodeNotFound):
			return nil, fmt.Errorf("%s: %w", path, fs.ErrNotExist)
		case runnerapi.IsCode(err, runnerapi.CodeTooLarge):
			return nil, fmt.Errorf("%s: %w", path, errHostTooLarge)
		case err != nil:
			return nil, err
		}
		return out.Data, nil
	}
	f, err := homefs.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s: %w", path, errHostTooLarge)
	}
	return data, nil
}

// remove removes a file or an empty folder; all removes a folder with what
// it holds. A path that is gone is no error.
func (h *host) remove(ctx context.Context, path string, all bool) error {
	if h.rc != nil {
		return h.call(ctx, runnerCallTimeout, runnerapi.PathSysRemove, runnerapi.RemoveRequest{Path: path, All: all}, nil)
	}
	var err error
	if all {
		err = homefs.RemoveAll(path)
	} else {
		err = homefs.Remove(path)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// hostEntry is one entry of a folder on a machine.
type hostEntry struct {
	name    string
	dir     bool
	regular bool
	modTime time.Time
}

// readDir lists a folder on the machine, at most runnerapi.MaxListEntries
// on a runner. A folder that is not there is fs.ErrNotExist.
func (h *host) readDir(ctx context.Context, path string) ([]hostEntry, error) {
	if h.rc != nil {
		var out runnerapi.ListResponse
		err := h.call(ctx, runnerCallTimeout, runnerapi.PathSysList, runnerapi.ListRequest{Path: path}, &out)
		if runnerapi.IsCode(err, runnerapi.CodeNotFound) {
			return nil, fmt.Errorf("%s: %w", path, fs.ErrNotExist)
		}
		if err != nil {
			return nil, err
		}
		entries := make([]hostEntry, 0, len(out.Entries))
		for _, e := range out.Entries {
			entries = append(entries, hostEntry{name: e.Name, dir: e.Dir, regular: e.Regular, modTime: e.ModTime})
		}
		return entries, nil
	}
	list, err := homefs.ReadDir(path)
	if err != nil {
		return nil, err
	}
	entries := make([]hostEntry, 0, len(list))
	for _, e := range list {
		info, err := e.Info()
		if err != nil {
			continue
		}
		entries = append(entries, hostEntry{name: e.Name(), dir: e.IsDir(), regular: e.Type().IsRegular(), modTime: info.ModTime()})
	}
	return entries, nil
}

// symlink points link at target, replacing what is there.
func (h *host) symlink(ctx context.Context, target, link string) error {
	if h.rc != nil {
		return h.call(ctx, runnerCallTimeout, runnerapi.PathSysSymlink, runnerapi.SymlinkRequest{Target: target, Link: link}, nil)
	}
	return replaceSymlink(target, link)
}

// lookupUser is an account of the machine.
func (h *host) lookupUser(ctx context.Context, name string) (*user.User, error) {
	if h.rc == nil {
		return agentUserLookup(name)
	}
	var out runnerapi.UserResponse
	err := h.call(ctx, runnerCallTimeout, runnerapi.PathSysUser, runnerapi.UserRequest{Name: name}, &out)
	if runnerapi.IsCode(err, runnerapi.CodeNotFound) {
		return nil, user.UnknownUserError(name)
	}
	if err != nil {
		return nil, err
	}
	return &user.User{Username: name, Uid: out.UID, Gid: out.GID, HomeDir: out.Home}, nil
}

// lookPath finds a program on the machine's PATH; local is the lookup this
// machine uses (a test's seam).
func (h *host) lookPath(ctx context.Context, name string, local func(string) (string, error)) (string, error) {
	if h.rc == nil {
		return local(name)
	}
	if strings.Contains(name, "/") {
		st, err := h.stat(ctx, name)
		if err != nil {
			return "", err
		}
		if !st.isRegular() || st.mode&0o111 == 0 {
			return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
		}
		return name, nil
	}
	var out runnerapi.LookPathResponse
	err := h.call(ctx, runnerCallTimeout, runnerapi.PathSysLookPath, runnerapi.LookPathRequest{Name: name}, &out)
	if runnerapi.IsCode(err, runnerapi.CodeNotFound) {
		return "", &exec.Error{Name: name, Err: exec.ErrNotFound}
	}
	if err != nil {
		return "", err
	}
	return out.Path, nil
}

// lookAgentBinary is lookAgentBinary on the machine: the real agent binary
// on its PATH, never a run's wrapper.
func (h *host) lookAgentBinary(ctx context.Context, binary string) (string, error) {
	if h.rc == nil {
		return lookAgentBinary(binary)
	}
	if strings.Contains(binary, "/") {
		return h.lookPath(ctx, binary, nil)
	}
	var dirs []string
	for _, dir := range filepath.SplitList(h.getenv("PATH")) {
		if dir != "" && filepath.IsAbs(dir) && !isTaskScopeDir(dir) {
			dirs = append(dirs, dir)
		}
	}
	for len(dirs) > 0 {
		var out runnerapi.LookPathResponse
		err := h.call(ctx, runnerCallTimeout, runnerapi.PathSysLookPath, runnerapi.LookPathRequest{Name: binary, Dirs: dirs}, &out)
		if runnerapi.IsCode(err, runnerapi.CodeNotFound) {
			break
		}
		if err != nil {
			return "", err
		}
		if !generatedScriptHeader(string(out.Head)) {
			return out.Path, nil
		}
		// A generated script: look on in the folders after it.
		i := 0
		for i < len(dirs) && dirs[i] != out.Dir {
			i++
		}
		dirs = dirs[min(i+1, len(dirs)):]
	}
	return "", &exec.Error{Name: binary, Err: exec.ErrNotFound}
}
