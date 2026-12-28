package agentproc

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// EndScope's waits; tests shorten them.
var (
	// scopeTermGrace is how long the processes left in an ended run's scope
	// have after SIGTERM to leave on their own: a browser writes its
	// profile, a database its files.
	scopeTermGrace = 5 * time.Second
	// scopeKillWait is how long the kernel is waited on to empty the scope
	// after its cgroup.kill.
	scopeKillWait = 2 * time.Second
	// terminate sends SIGTERM to pid while still reports that it is the
	// process meant. The handle is taken first (a pidfd on Linux), so a pid
	// that is reused after the look is never signalled.
	terminate = func(pid int, still func() bool) {
		p, err := os.FindProcess(pid)
		if err != nil {
			return
		}
		defer func() { _ = p.Release() }()
		if still() {
			_ = p.Signal(syscall.SIGTERM)
		}
	}
)

// ScopeProcess is one process in a run's scope.
type ScopeProcess struct {
	PID int `json:"pid"`
	// Name is its program's file name, or the name the kernel has for it
	// when the program cannot be read (another user's process). Never its
	// arguments: they may hold a secret.
	Name string `json:"name"`
}

// ScopeEnd is what EndScope found in a scope and what it left there.
type ScopeEnd struct {
	// Processes were in the scope, and Memory is what they and the scope's
	// cache used, in bytes. No processes: there was nothing to end.
	Processes []ScopeProcess
	Memory    int64
	// Kept reports that one of the protected processes runs in the scope, so
	// nothing in it was ended.
	Kept bool
	// Left are the processes still there afterwards.
	Left []ScopeProcess
}

// EndScope ends every process in the cgroup named unit at path, the scope of
// a run that has ended: SIGTERM, then after a grace 1 in the scope's
// cgroup.kill (cgroup v2, Linux 5.14+), with which the kernel kills what is
// left whatever its user, session or process group. SIGTERM reaches only
// processes of this user; an agent user's get the kill alone.
//
// protect are processes that must live on: this server or runner and its
// terminal runtime, which every agent runs under. They get into a run's
// scope when Delta Agent was started from that run's shell. While one is in
// the scope, or in a cgroup below it, EndScope ends nothing.
//
// A scope that is gone or empty is no error and no processes. An error
// means processes are still there (Left).
func EndScope(ctx context.Context, root, cgroupRoot, unit, path string, protect []int) (ScopeEnd, error) {
	dir, err := scopeDir(cgroupRoot, unit, path)
	if err != nil {
		return ScopeEnd{}, err
	}
	var end ScopeEnd
	if end.Processes = scopeProcesses(root, dir); len(end.Processes) == 0 {
		return end, nil
	}
	if n, err := readLimit(filepath.Join(dir, "memory.current")); err == nil {
		end.Memory = n
	}
	scope := filepath.Clean("/" + path)
	inScope := func(pid int) bool {
		cg := cgroupOf(root, pid)
		return cg == scope || strings.HasPrefix(cg, scope+"/")
	}
	if slices.ContainsFunc(protect, inScope) {
		end.Kept, end.Left = true, end.Processes
		return end, nil
	}
	for _, p := range end.Processes {
		if p.PID > 1 {
			terminate(p.PID, func() bool { return inScope(p.PID) })
		}
	}
	if scopeEmpties(ctx, dir, scopeTermGrace) {
		return end, nil
	}
	if err := ctx.Err(); err != nil {
		end.Left = scopeProcesses(root, dir)
		return end, err
	}
	if err := killScope(dir); err != nil {
		end.Left = scopeProcesses(root, dir)
		return end, err
	}
	if !scopeEmpties(ctx, dir, scopeKillWait) {
		if end.Left = scopeProcesses(root, dir); len(end.Left) > 0 {
			return end, errors.New("still running after SIGKILL")
		}
	}
	return end, nil
}

// InScope reports whether pid runs in the cgroup named unit, wherever that
// is, or in one below it.
func InScope(root string, pid int, unit string) bool {
	return slices.Contains(strings.Split(cgroupOf(root, pid), "/"), unit)
}

// killScope writes 1 to the cgroup.kill of the cgroup at dir. One that is
// gone meanwhile is no error.
func killScope(dir string) error {
	// O_WRONLY without O_CREATE: see LiftMemoryHigh.
	f, err := os.OpenFile(filepath.Join(dir, "cgroup.kill"), os.O_WRONLY, 0)
	if errors.Is(err, fs.ErrNotExist) {
		if _, serr := os.Stat(dir); errors.Is(serr, fs.ErrNotExist) {
			return nil
		}
		return errors.New("this kernel has no cgroup.kill (it needs Linux 5.14)")
	}
	if err != nil {
		return err
	}
	_, err = f.WriteString("1")
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("cgroup.kill: %w", err)
	}
	return nil
}

// scopeEmpties waits up to d for the cgroup at dir, and those below it, to
// hold no process.
func scopeEmpties(ctx context.Context, dir string, d time.Duration) bool {
	deadline := time.Now().Add(d)
	for {
		if len(scopePIDs(dir)) == 0 {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// scopePIDs are the processes in the cgroup at dir and in those below it: a
// run may have made some of its own.
func scopePIDs(dir string) []int {
	var pids []int
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.IsDir() {
			// One that is gone meanwhile holds nothing.
			return nil
		}
		b, err := os.ReadFile(filepath.Join(path, "cgroup.procs"))
		if err != nil {
			return nil
		}
		for _, f := range strings.Fields(string(b)) {
			// 0 is a process of another pid namespace.
			if pid, err := strconv.Atoi(f); err == nil && !slices.Contains(pids, pid) {
				pids = append(pids, pid)
			}
		}
		return nil
	})
	return pids
}

func scopeProcesses(root, dir string) []ScopeProcess {
	pids := scopePIDs(dir)
	out := make([]ScopeProcess, 0, len(pids))
	for _, pid := range pids {
		out = append(out, ScopeProcess{PID: pid, Name: processName(root, pid)})
	}
	return out
}

// processName is the file name of pid's program, else its comm, in plain
// characters: it is shown on the task, and an agent chooses both.
func processName(root string, pid int) string {
	dir := filepath.Join(root, strconv.Itoa(pid))
	name := ""
	if exe, err := os.Readlink(filepath.Join(dir, "exe")); err == nil {
		name = filepath.Base(strings.TrimSuffix(exe, " (deleted)"))
	} else if b, err := os.ReadFile(filepath.Join(dir, "comm")); err == nil {
		name = strings.TrimSpace(string(b))
	}
	name = strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', strings.ContainsRune(" ._+-:", r):
			return r
		}
		return '?'
	}, name)
	if len(name) > 40 {
		name = name[:40]
	}
	if name == "" {
		return "?"
	}
	return name
}
