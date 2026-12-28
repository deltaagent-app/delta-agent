// Package runnersys serves the machine operations (runnerapi/sys.go)
// a runner prepares a task's launch with: commands, files, users
// and executables of its own machine. The runner mounts it; the server's
// tests mount it on a temporary folder as a fake runner's machine.
package runnersys

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/runnerapi"
)

// The machine operations the server runs a task's launch with on this
// machine: its wrapper, its MCP configuration files, the agent user's
// grants, an OpenCode session. They act as this process's own user, like
// everything a runner's terminals run.

const (
	// execTimeout is a command's bound when the server names none.
	execTimeout = 2 * time.Minute
	// execMaxTimeout is the longest a command may run.
	execMaxTimeout = 30 * time.Minute
	// execMaxOutput bounds each of a command's stdout and stderr.
	execMaxOutput = 16 << 20
	// execDefaultOutput is that bound when the server names none.
	execDefaultOutput = 4 << 20
	// execWaitDelay is how long a killed command's output may still drain.
	execWaitDelay = 5 * time.Second
	// sysReadMax bounds one sys/read answer.
	sysReadMax = 32 << 20
	// maxWriteBytes bounds one sys/write request.
	maxWriteBytes = 64 << 20
)

// Machine is the machine the operations act on: its data directory and the
// home of the user they run as, which they refuse to remove.
type Machine struct {
	DataDir string
	Home    string
	// Executable is the runner's own binary (Facts.Executable).
	Executable string
}

// Routes registers the machine operations on mux.
func (r *Machine) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+runnerapi.PathSysFacts, r.sysFacts)
	mux.HandleFunc("POST "+runnerapi.PathSysExec, r.sysExec)
	mux.HandleFunc("POST "+runnerapi.PathSysStat, r.sysStat)
	mux.HandleFunc("POST "+runnerapi.PathSysWrite, r.sysWrite)
	mux.HandleFunc("POST "+runnerapi.PathSysMkdir, r.sysMkdir)
	mux.HandleFunc("POST "+runnerapi.PathSysRead, r.sysRead)
	mux.HandleFunc("POST "+runnerapi.PathSysRemove, r.sysRemove)
	mux.HandleFunc("POST "+runnerapi.PathSysSymlink, r.sysSymlink)
	mux.HandleFunc("POST "+runnerapi.PathSysUser, r.sysUser)
	mux.HandleFunc("POST "+runnerapi.PathSysLookPath, r.sysLookPath)
	mux.HandleFunc("POST "+runnerapi.PathSysList, r.sysList)
}

// sysList lists a folder: names, kinds and change times, at most
// runnerapi.MaxListEntries.
func (r *Machine) sysList(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.ListRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "path", in.Path) {
		return
	}
	entries, err := os.ReadDir(in.Path)
	if err != nil {
		writeFSError(w, err)
		return
	}
	out := runnerapi.ListResponse{Entries: []runnerapi.ListEntry{}}
	for _, e := range entries {
		if len(out.Entries) == runnerapi.MaxListEntries {
			break
		}
		info, err := e.Info()
		if err != nil {
			// Gone since it was listed.
			continue
		}
		out.Entries = append(out.Entries, runnerapi.ListEntry{
			Name: e.Name(), Dir: e.IsDir(), Regular: e.Type().IsRegular(), ModTime: info.ModTime(),
		})
	}
	runnerapi.WriteJSON(w, http.StatusOK, out)
}

// Facts describes this machine.
func (r *Machine) Facts() runnerapi.Facts {
	f := runnerapi.Facts{
		OS:         runtime.GOOS,
		UID:        os.Getuid(),
		GID:        os.Getgid(),
		Home:       r.Home,
		DataDir:    r.DataDir,
		Executable: r.Executable,
		Env:        map[string]string{},
	}
	for _, k := range runnerapi.FactsEnv {
		if v, ok := os.LookupEnv(k); ok {
			f.Env[k] = v
		}
	}
	return f
}

func (r *Machine) sysFacts(w http.ResponseWriter, _ *http.Request) {
	runnerapi.WriteJSON(w, http.StatusOK, r.Facts())
}

// limitedBuffer keeps the first max bytes written to it.
type limitedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.buf.Len(); room > 0 {
		if len(p) > room {
			b.buf.Write(p[:room])
		} else {
			b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (r *Machine) sysExec(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.ExecRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	if len(in.Argv) == 0 || in.Argv[0] == "" {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "argv is required")
		return
	}
	if in.Dir != "" && !absolute(w, "dir", in.Dir) {
		return
	}
	timeout := execTimeout
	if in.TimeoutMS > 0 {
		timeout = min(time.Duration(in.TimeoutMS)*time.Millisecond, execMaxTimeout)
	}
	limit := execDefaultOutput
	if in.MaxOutput > 0 {
		limit = min(in.MaxOutput, execMaxOutput)
	}
	ctx, cancel := context.WithTimeout(req.Context(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, in.Argv[0], in.Argv[1:]...)
	cmd.Dir = in.Dir
	if len(in.Env) > 0 {
		cmd.Env = append(os.Environ(), in.Env...)
	}
	if len(in.Stdin) > 0 {
		cmd.Stdin = bytes.NewReader(in.Stdin)
	}
	stdout := &limitedBuffer{max: limit}
	stderr := &limitedBuffer{max: limit}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.WaitDelay = execWaitDelay
	err := cmd.Run()
	out := runnerapi.ExecResponse{Stdout: stdout.buf.Bytes(), Stderr: stderr.buf.Bytes()}
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit) && exit.Exited() && ctx.Err() == nil:
		out.ExitCode = exit.ExitCode()
	default:
		out.ExitCode = -1
		out.Error = err.Error()
		if ctx.Err() != nil && req.Context().Err() == nil {
			out.Error = "timed out after " + timeout.String() + ": " + err.Error()
		}
	}
	runnerapi.WriteJSON(w, http.StatusOK, out)
}

func (r *Machine) sysStat(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.StatRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "path", in.Path) {
		return
	}
	stat := os.Stat
	if in.Lstat {
		stat = os.Lstat
	}
	info, err := stat(in.Path)
	if errors.Is(err, fs.ErrNotExist) {
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.StatResponse{})
		return
	}
	if err != nil {
		writeFSError(w, err)
		return
	}
	out := runnerapi.StatResponse{Exists: true, Mode: uint32(info.Mode()), Size: info.Size()}
	out.Dev, out.UID, out.GID, out.Owned = fileIDs(info)
	if info.Mode()&fs.ModeSymlink != 0 {
		out.Link, _ = os.Readlink(in.Path)
	}
	if resolved, err := filepath.EvalSymlinks(in.Path); err == nil {
		out.Resolved = resolved
	}
	runnerapi.WriteJSON(w, http.StatusOK, out)
}

func writeFSError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		runnerapi.WriteError(w, http.StatusNotFound, runnerapi.CodeNotFound, err.Error())
	case errors.Is(err, fs.ErrPermission):
		runnerapi.WriteError(w, http.StatusForbidden, runnerapi.CodeInvalid, err.Error())
	default:
		runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
	}
}

// writeAtomic replaces path with data through a temporary file in its
// folder: a shell may be running the old copy of a wrapper, and must never
// read half a file.
func writeAtomic(path string, data []byte, mode fs.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		return fail(err)
	}
	if _, err := tmp.Write(data); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

func (r *Machine) sysWrite(w http.ResponseWriter, req *http.Request) {
	req.Body = http.MaxBytesReader(w, req.Body, maxWriteBytes)
	var in runnerapi.WriteRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "path", in.Path) {
		return
	}
	if in.DirMode != 0 {
		if err := os.MkdirAll(filepath.Dir(in.Path), fs.FileMode(in.DirMode).Perm()); err != nil {
			writeFSError(w, err)
			return
		}
	}
	mode := fs.FileMode(in.Mode).Perm()
	if mode == 0 {
		mode = 0o600
	}
	if err := writeAtomic(in.Path, in.Data, mode); err != nil {
		writeFSError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, struct{}{})
}

func (r *Machine) sysMkdir(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.MkdirRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "path", in.Path) {
		return
	}
	mode := fs.FileMode(in.Mode).Perm()
	if mode == 0 {
		mode = 0o700
	}
	if err := os.MkdirAll(in.Path, mode); err != nil {
		writeFSError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, struct{}{})
}

func (r *Machine) sysRead(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.ReadRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "path", in.Path) {
		return
	}
	limit := in.Max
	if limit <= 0 || limit > sysReadMax {
		limit = sysReadMax
	}
	f, err := os.Open(in.Path)
	if err != nil {
		writeFSError(w, err)
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		writeFSError(w, err)
		return
	}
	if int64(len(data)) > limit {
		runnerapi.WriteError(w, http.StatusRequestEntityTooLarge, runnerapi.CodeTooLarge, in.Path+" is larger than the read allows")
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.FileReadResponse{Data: data})
}

func (r *Machine) sysRemove(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.RemoveRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "path", in.Path) {
		return
	}
	clean := filepath.Clean(in.Path)
	if clean == "/" || clean == filepath.Clean(r.Home) || clean == filepath.Clean(r.DataDir) {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "refusing to remove "+clean)
		return
	}
	var err error
	if in.All {
		err = os.RemoveAll(clean)
	} else {
		err = os.Remove(clean)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		writeFSError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.RemovedResponse{Removed: err == nil})
}

func (r *Machine) sysSymlink(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.SymlinkRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "link", in.Link) {
		return
	}
	if cur, err := os.Readlink(in.Link); err == nil && cur == in.Target {
		runnerapi.WriteJSON(w, http.StatusOK, struct{}{})
		return
	}
	tmp := in.Link + ".tmp"
	_ = os.Remove(tmp)
	if err := os.Symlink(in.Target, tmp); err != nil {
		writeFSError(w, err)
		return
	}
	if err := os.Rename(tmp, in.Link); err != nil {
		_ = os.Remove(tmp)
		writeFSError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, struct{}{})
}

func (r *Machine) sysUser(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.UserRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	u, err := user.Lookup(in.Name)
	if err != nil {
		var unknown user.UnknownUserError
		if errors.As(err, &unknown) {
			runnerapi.WriteError(w, http.StatusNotFound, runnerapi.CodeNotFound, err.Error())
			return
		}
		runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.UserResponse{UID: u.Uid, GID: u.Gid, Home: u.HomeDir})
}

// lookPathHead is how much of a found file sys/lookpath returns.
const lookPathHead = 128

func (r *Machine) sysLookPath(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.LookPathRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	if in.Name == "" || strings.ContainsRune(in.Name, '/') {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "name must be a bare program name")
		return
	}
	dirs := in.Dirs
	if len(dirs) == 0 {
		dirs = filepath.SplitList(os.Getenv("PATH"))
	}
	for _, dir := range dirs {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		path := filepath.Join(dir, in.Name)
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
			continue
		}
		out := runnerapi.LookPathResponse{Path: path, Dir: dir}
		if f, err := os.Open(path); err == nil {
			head := make([]byte, lookPathHead)
			n, _ := io.ReadFull(f, head)
			_ = f.Close()
			out.Head = head[:n]
		}
		runnerapi.WriteJSON(w, http.StatusOK, out)
		return
	}
	runnerapi.WriteError(w, http.StatusNotFound, runnerapi.CodeNotFound, in.Name+" not found")
}

// absolute refuses a path that is not absolute.
func absolute(w http.ResponseWriter, what, path string) bool {
	if path == "" || !filepath.IsAbs(path) {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, what+" must be an absolute path")
		return false
	}
	return true
}
