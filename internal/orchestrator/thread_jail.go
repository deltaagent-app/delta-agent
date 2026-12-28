package orchestrator

import (
	"bytes"
	"context"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/checkrun"
)

// The jail an Agent reply is written in, whichever agent CLI writes it
// (thread_claude.go, thread_codex.go). The checks before it are the same for
// each, and so is how it starts, is stopped and says why it did not run.

// turnIsolation is errTurnIsolation naming the check that failed. Only the
// server log shows the reason: it may carry host paths, never a credential.
func turnIsolation(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{errTurnIsolation}, args...)...)
}

// bwrapPath is a variable so a test can supply a sandbox that fails.
var bwrapPath = "/usr/bin/bwrap"

// jailPlatform refuses a machine the jail was never verified on.
func jailPlatform() error {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		return turnIsolation("the server runs on %s/%s, not linux/amd64", runtime.GOOS, runtime.GOARCH)
	}
	return nil
}

// chatJail is the jail with binary as /claude or /codex (as) and nothing to
// run yet, and the folder its libraries come from.
//
// The only host files visible in it are the executable, dynamic loader,
// specific libraries, DNS configuration and CA bundle. No /home, shell, git,
// host /proc, runtime sockets, settings, hooks or CLI sessions. Network is
// for the trusted CLI itself. Never launch without this jail.
func chatJail(binary, as string) (args []string, lib string, err error) {
	if err := jailPlatform(); err != nil {
		return nil, "", err
	}
	// Checked here because inside a task scope systemd-run starts whether or
	// not bwrap exists.
	if err := hostFile(bwrapPath); err != nil {
		return nil, "", turnIsolation("Bubblewrap: %w", err)
	}
	args = []string{bwrapPath, "--unshare-all", "--share-net", "--die-with-parent", "--new-session", "--cap-drop", "ALL",
		"--unsetenv", "XDG_RUNTIME_DIR", "--tmpfs", "/tmp", "--dev", "/dev", "--proc", "/proc", "--dir", "/chat", "--chdir", "/chat", "--ro-bind", binary, as}
	lib = "/usr/lib"
	if _, err := os.Stat("/lib/x86_64-linux-gnu/libc.so.6"); err == nil {
		lib = "/lib/x86_64-linux-gnu"
	}
	files := []string{"/lib64/ld-linux-x86-64.so.2", "/etc/resolv.conf", "/etc/ssl/certs/ca-certificates.crt"}
	for _, name := range []string{"libc.so.6", "librt.so.1", "libm.so.6", "libpthread.so.0", "libdl.so.2"} {
		files = append(files, filepath.Join(lib, name))
	}
	for _, file := range files {
		if err := hostFile(file); err != nil {
			return nil, "", turnIsolation("a file the sandbox needs: %w", err)
		}
		args = append(args, "--ro-bind", file, file)
	}
	return args, lib, nil
}

// bindLinked adds the shared libraries in lib that binary links to, and
// theirs, one file each. A distribution's build of a CLI links to more than
// chatJail binds. One that is not in lib is named: without it the CLI would
// not start.
func bindLinked(args []string, binary, lib string) ([]string, error) {
	for todo := []string{binary}; len(todo) > 0; todo = todo[1:] {
		f, err := elf.Open(todo[0])
		if err != nil {
			return nil, turnIsolation("%s is not a program the sandbox can start by itself: %w", todo[0], err)
		}
		names, err := f.ImportedLibraries()
		_ = f.Close()
		if err != nil {
			return nil, turnIsolation("the libraries of %s: %w", todo[0], err)
		}
		for _, name := range names {
			path := filepath.Join(lib, name)
			if strings.HasPrefix(name, "ld-linux") || slices.Contains(args, path) {
				continue
			}
			if name != filepath.Base(name) {
				return nil, turnIsolation("%s links to %q, which is not a library's name", todo[0], name)
			}
			if err := hostFile(path); err != nil {
				return nil, turnIsolation("a library %s links to: %w", todo[0], err)
			}
			args, todo = append(args, "--ro-bind", path, path), append(todo, path)
		}
	}
	return args, nil
}

// hostFile reports why path is not a regular file (links followed).
func hostFile(path string) error {
	info, err := os.Stat(path)
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%s is not a regular file", path)
	}
	return err
}

// logTurnRefusal tells the admin which check failed: the person sees only the
// failure code. A turn that was stopped is not a refusal.
func (o *Orchestrator) logTurnRefusal(ctx context.Context, err error) {
	if ctx.Err() == nil && (errors.Is(err, errTurnDisabled) || errors.Is(err, errTurnIsolation)) {
		o.log.Warn("Agent reply refused: this server cannot run it", "err", err)
	}
}

// jailAllowed refuses a reply this server cannot or may not have kind write.
// How the server is set up comes before whether the agent is on: turning it
// on would not help there.
func (o *Orchestrator) jailAllowed(kind string) error {
	cfg := o.conf()
	switch {
	case cfg.Container.Enabled:
		return turnIsolation("agents run in containers ([container] enabled)")
	case cfg.AgentUser.Enabled():
		return turnIsolation("agents run as a separate user ([agent_user] name)")
	case o.Offline():
		return turnIsolation("offline mode is on ([network] offline)")
	case !cfg.AllowedAgent(kind):
		return fmt.Errorf("%w: %s is not in [agents] allowed", errTurnDisabled, kind)
	}
	return nil
}

// jailBinary is the program of kind's CLI, which the log calls name.
func (o *Orchestrator) jailBinary(kind, name string) (string, error) {
	adapter, ok := o.adapterFor(kind)
	if !ok {
		return "", turnIsolation("no adapter for %s", kind)
	}
	binary, err := lookAgentBinary(adapter.Spec().Binary)
	if err != nil {
		return "", turnIsolation("%s: %w", name, err)
	}
	if !filepath.IsAbs(binary) {
		return "", turnIsolation("%s: %s is not an absolute path", name, binary)
	}
	if binary, err = filepath.EvalSymlinks(binary); err != nil {
		return "", turnIsolation("%s: %w", name, err)
	}
	return binary, nil
}

// jailRun is an agent CLI to start in the jail.
type jailRun struct {
	// name is what the log calls it.
	name string
	// args are chatJail's, then "--" and the command.
	args []string
	// env is all it gets of an environment.
	env []string
	// files exist only in the jail: what no argument may carry.
	files []jailFile
	// stdin is all of its input; without it the jail has a pipe to write to.
	stdin io.Reader
}

type jailFile struct {
	path string
	data []byte
}

// jail is an agent CLI running in it. end has to be called.
type jail struct {
	name   string
	cmd    *exec.Cmd
	stdin  io.WriteCloser // nil when jailRun had the input
	stdout io.Reader
	stderr *checkrun.TailBuffer
	status *os.File
}

// startJail starts r, in a task scope when tasks run in one. It ends when ctx
// does.
func (o *Orchestrator) startJail(ctx context.Context, r jailRun) (_ *jail, err error) {
	// For jailExit: the first of cmd.ExtraFiles below. systemd-run hands it
	// on, and bwrap keeps it from the CLI.
	args := slices.Insert(slices.Clone(r.args), 1, "--json-status-fd", "3")
	for i, f := range r.files {
		args = slices.Insert(args, 1, "--ro-bind-data", strconv.Itoa(4+i), f.path)
	}
	env := slices.Clone(r.env)
	if ts := o.conf().TaskScope; ts.TaskScopeEnabled() {
		runner, why := TaskScopeRunner()
		if runner == "" {
			return nil, turnIsolation("task scope: %s", why.Text(nil))
		}
		if err := o.applySliceLimit(ctx, o.localHost()); err != nil {
			return nil, turnIsolation("task scope: set slice_memory_high: %w", err)
		}
		scope := []string{runner, "--user", "--scope", "--quiet", "--slice=" + ts.Slice}
		support := systemdRunSupportOn(ctx, o.localHost(), runner)
		if support.noExpand {
			scope = append(scope, "--expand-environment=no")
		}
		for _, prop := range taskScopeProperties(ts, support) {
			scope = append(scope, "--property="+prop)
		}
		args = append(append(scope, "--"), args...)
		env = append(env, "XDG_RUNTIME_DIR="+os.Getenv("XDG_RUNTIME_DIR"))
	}
	if o.pausedFor("") != nil {
		return nil, context.Canceled
	}
	if o.Offline() {
		return nil, turnIsolation("offline mode was turned on ([network] offline)")
	}
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	cmd.Dir = "/"
	cmd.Env = env
	cmd.WaitDelay = time.Second
	j := &jail{name: r.name, cmd: cmd, stderr: checkrun.NewTailBuffer(4 << 10)}
	cmd.Stderr = j.stderr
	if cmd.Stdin = r.stdin; r.stdin == nil {
		if j.stdin, err = cmd.StdinPipe(); err != nil {
			return nil, turnIsolation("open its input: %w", err)
		}
	}
	if j.stdout, err = cmd.StdoutPipe(); err != nil {
		return nil, turnIsolation("open the reply stream: %w", err)
	}
	status, statusW, err := os.Pipe()
	if err != nil {
		return nil, turnIsolation("open the sandbox status: %w", err)
	}
	j.status = status
	cmd.ExtraFiles = []*os.File{statusW}
	for _, f := range r.files {
		read, write, pipeErr := os.Pipe()
		if pipeErr != nil {
			err = turnIsolation("open a file of the sandbox: %w", pipeErr)
			break
		}
		cmd.ExtraFiles = append(cmd.ExtraFiles, read)
		// It ends once bwrap has read it, or, below, with the reading end.
		go func() {
			_, _ = write.Write(f.data)
			_ = write.Close()
		}()
	}
	if err == nil {
		if err = cmd.Start(); err != nil {
			err = turnIsolation("start the sandbox: %w", err)
		}
	}
	for _, f := range cmd.ExtraFiles { // only the child holds them now
		_ = f.Close()
	}
	if err != nil {
		_ = status.Close()
		return nil, err
	}
	return j, nil
}

// end stops the jail when reading its output failed with err, or once it said
// all (done), and waits for it. notBegun tells that it ended before the CLI
// began: then the reason is why.
func (j *jail) end(err error, done, notBegun bool, mask *secretMasker) error {
	defer j.status.Close()
	if err != nil || done {
		_ = j.cmd.Process.Kill()
	}
	waitErr := j.cmd.Wait()
	if notBegun {
		_ = j.status.SetReadDeadline(time.Now().Add(time.Second))
		return jailExit(j.name, j.cmd.ProcessState, j.status, j.stderr, mask)
	}
	if done {
		return err // that it was killed says nothing
	}
	return errors.Join(err, waitErr)
}

// jailExit names why the sandbox ended before the CLI in it, name, began.
// bwrap reports an exit code on status only if the program inside it ran. A
// normal exit without one means stderr holds only what systemd-run or bwrap
// wrote, which is the reason. In any other case the CLI may have written
// there, and that can quote the private conversation: only the exit is named.
func jailExit(name string, ps *os.ProcessState, status io.Reader, stderr *checkrun.TailBuffer, mask *secretMasker) error {
	report, err := io.ReadAll(io.LimitReader(status, 4<<10))
	if err != nil || ps == nil || !ps.Exited() || bytes.Contains(report, []byte(`"exit-code"`)) {
		return turnIsolation("%s ended before its reply began (%s); its error output is not logged, it can quote the conversation", name, ps)
	}
	reason, truncated := stderr.Result()
	if truncated { // the first line is partial, which could hide a value from mask
		_, reason, _ = strings.Cut(reason, "\n")
	}
	if reason = strings.TrimSpace(reason); reason == "" {
		reason = "no reason given"
	}
	return turnIsolation("the sandbox did not start (%s): %s", ps, mask.Mask(reason))
}
