//go:build linux

package scratchpad

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func supportedPlatform() bool { return true }

func (c Cleaner) inUse(ctx context.Context, dir, sessionID string) ([]int, error) {
	return c.inUseSince(ctx, dir, sessionID, time.Time{})
}

func (c Cleaner) inUseSince(ctx context.Context, dir, sessionID string, sessionStartedAt time.Time) ([]int, error) {
	entries, err := os.ReadDir(c.ProcRoot)
	if err != nil {
		return nil, fmt.Errorf("inspect live processes: %w", err)
	}
	var pids []int
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		if c.SelfPID > 0 && pid == c.SelfPID {
			continue
		}
		info, err := entry.Info()
		if processGone(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("inspect process %d: %w", pid, err)
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok {
			continue
		}
		sameUser := int(stat.Uid) == c.UID
		// Command lines are normally world-readable. Check every user's argv
		// for an explicit session/path reference before requiring the deeper
		// same-user inspection below (the scratch directory itself is mode 0700).
		cmdline, err := os.ReadFile(filepath.Join(c.ProcRoot, entry.Name(), "cmdline"))
		if processGone(err) {
			continue
		}
		if err != nil {
			if !sameUser {
				continue
			}
			return nil, fmt.Errorf("inspect process %d: %w", pid, err)
		}
		if bytes.Contains(cmdline, []byte(sessionID)) || bytes.Contains(cmdline, []byte(dir)) {
			pids = append(pids, pid)
			continue
		}
		if !sameUser {
			continue
		}
		used, err := processUsesSince(ctx, filepath.Join(c.ProcRoot, entry.Name()), dir, sessionID, sessionStartedAt)
		if processGone(err) {
			continue // the process exited while it was being inspected
		}
		if err != nil {
			return nil, fmt.Errorf("inspect process %d: %w", pid, err)
		}
		if used {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}

// processGone reports whether err means the process exited during the scan.
// Opening a path under a missing /proc/<pid> gives ENOENT, but a process that
// exits between the path lookup and the open or read gives ESRCH, which
// fs.ErrNotExist does not match.
func processGone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

func processUses(ctx context.Context, proc, dir, sessionID string) (bool, error) {
	return processUsesSince(ctx, proc, dir, sessionID, time.Time{})
}

// processUsesSince errs on the side of keeping the scratchpad: an unreadable
// process surface is not evidence that the session is unused. A
// permission-refused same-user process whose readable argv does not name the
// scratchpad is ignored only when its start predates the session or its live,
// un-reparented ancestor chain leads to an unrelated process that predates the
// session. Zombies are ignored because they hold no files or working directory.
func processUsesSince(ctx context.Context, proc, dir, sessionID string, sessionStartedAt time.Time) (bool, error) {
	stat, err := os.ReadFile(filepath.Join(proc, "stat"))
	if err != nil {
		return false, err
	}
	statInfo, err := parseProcessStat(stat)
	if err != nil {
		return false, err
	}
	switch statInfo.state {
	case 'Z', 'X':
		return false, nil
	}
	cmdline, err := os.ReadFile(filepath.Join(proc, "cmdline"))
	if err != nil {
		return false, err
	}
	if bytes.Contains(cmdline, []byte(sessionID)) || bytes.Contains(cmdline, []byte(dir)) {
		return true, nil
	}
	used, err := processUsesSurfaces(ctx, proc, dir, sessionID)
	if errors.Is(err, fs.ErrPermission) && processUnrelatedToSession(ctx, proc, statInfo, dir, sessionID, sessionStartedAt) {
		return false, nil
	}
	return used, err
}

func processUsesSurfaces(ctx context.Context, proc, dir, sessionID string) (bool, error) {
	environ, err := os.ReadFile(filepath.Join(proc, "environ"))
	if err != nil {
		return false, err
	}
	if bytes.Contains(environ, []byte(sessionID)) || bytes.Contains(environ, []byte(dir)) {
		return true, nil
	}
	for _, name := range []string{"cwd", "root", "exe"} {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		target, err := os.Readlink(filepath.Join(proc, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if pathWithin(target, dir) {
			return true, nil
		}
	}
	fds, err := os.ReadDir(filepath.Join(proc, "fd"))
	if err != nil {
		return false, err
	}
	for _, fd := range fds {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		target, err := os.Readlink(filepath.Join(proc, "fd", fd.Name()))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if pathWithin(target, dir) {
			return true, nil
		}
	}
	maps, err := os.Open(filepath.Join(proc, "maps"))
	if err != nil {
		return false, err
	}
	defer func() { _ = maps.Close() }()
	scanner := bufio.NewScanner(maps)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		line := scanner.Text()
		if !strings.Contains(line, dir) {
			continue
		}
		// The pathname is the remainder after the first slash. Fields cannot
		// parse it: paths may contain spaces and mappings may end in (deleted).
		if start := strings.IndexByte(line, '/'); start >= 0 && pathWithin(line[start:], dir) {
			return true, nil
		}
	}
	return false, scanner.Err()
}

type processStat struct {
	comm       string
	state      byte
	ppid       int
	sid        int
	tty        int
	startTicks int64
}

func parseProcessStat(data []byte) (processStat, error) {
	start := bytes.IndexByte(data, '(')
	end := bytes.LastIndexByte(data, ')')
	if start < 0 || end <= start {
		return processStat{}, errors.New("malformed process stat")
	}
	fields := bytes.Fields(data[end+1:])
	// Field 3 is state, 4 is ppid, 6 is session, 7 is tty_nr, and 22 is
	// starttime. Everything between the final ')' and starttime is numeric,
	// so comm may safely contain spaces or parentheses.
	if len(fields) < 20 || len(fields[0]) != 1 {
		return processStat{}, errors.New("malformed process stat")
	}
	ppid, err := strconv.Atoi(string(fields[1]))
	if err != nil {
		return processStat{}, fmt.Errorf("malformed process ppid: %w", err)
	}
	sid, err := strconv.Atoi(string(fields[3]))
	if err != nil {
		return processStat{}, fmt.Errorf("malformed process session: %w", err)
	}
	tty, err := strconv.Atoi(string(fields[4]))
	if err != nil {
		return processStat{}, fmt.Errorf("malformed process tty: %w", err)
	}
	startTicks, err := strconv.ParseInt(string(fields[19]), 10, 64)
	if err != nil {
		return processStat{}, fmt.Errorf("malformed process start time: %w", err)
	}
	return processStat{
		comm:       string(data[start+1 : end]),
		state:      fields[0][0],
		ppid:       ppid,
		sid:        sid,
		tty:        tty,
		startTicks: startTicks,
	}, nil
}

// processUnrelatedToSession reports whether a permission-refused same-user
// process proc (whose readable argv has already been checked) can be proven not
// to have been started by the session that began at sessionStartedAt.
//
// An unrelated-looking parent alone is not proof: when a process the session
// started loses its original parent, the kernel reparents it to PID 1 or the
// nearest child subreaper (such as systemd --user). To rule out reparenting,
// each hop must stay inside the parent's POSIX session—except a readable,
// already-verified intermediate PTY session leader (a new terminal tab opened
// in an existing terminal emulator)—and the chain must never pass through PID 1,
// a known subreaper/init, or a terminal runtime, nor enter a task scope or task
// workspace environment after the pre-session ancestor.
func processUnrelatedToSession(ctx context.Context, proc string, stat processStat, dir, sessionID string, sessionStartedAt time.Time) bool {
	if sessionStartedAt.IsZero() {
		return false
	}
	procRoot := filepath.Dir(proc)
	if processStartedBefore(procRoot, stat.startTicks, sessionStartedAt) {
		return true
	}
	pid, err := strconv.Atoi(filepath.Base(proc))
	if err != nil || pid <= 1 {
		return false
	}

	const maxParentDepth = 64
	seen := map[int]bool{pid: true}
	curPID := pid
	curStat := stat
	var intermediateTaskIDs []string

	for depth := range maxParentDepth {
		if ctx.Err() != nil {
			return false
		}
		parentPID := curStat.ppid
		if parentPID <= 1 || seen[parentPID] {
			return false
		}
		seen[parentPID] = true

		sameSession := curStat.sid > 0 && curStat.sid != curPID
		if !sameSession {
			if curPID == pid || curStat.sid != curPID || curStat.tty == 0 {
				return false
			}
		}

		parentProc := filepath.Join(procRoot, strconv.Itoa(parentPID))
		parentRawStat, err := os.ReadFile(filepath.Join(parentProc, "stat"))
		if err != nil {
			return false
		}
		parentStat, err := parseProcessStat(parentRawStat)
		if err != nil {
			return false
		}
		switch parentStat.state {
		case 'Z', 'X':
			return false
		}
		if parentStat.startTicks > curStat.startTicks {
			return false
		}
		if sameSession && parentStat.sid != curStat.sid {
			return false
		}

		parentCmdline, err := os.ReadFile(filepath.Join(parentProc, "cmdline"))
		if err != nil {
			return false
		}
		if bytes.Contains(parentCmdline, []byte(sessionID)) || bytes.Contains(parentCmdline, []byte(dir)) {
			return false
		}
		if isReaperOrRuntime(parentProc, parentStat, parentCmdline) {
			return false
		}

		parentOlder := processStartedBefore(procRoot, parentStat.startTicks, sessionStartedAt)
		used, surfErr := processUsesSurfaces(ctx, parentProc, dir, sessionID)
		if !parentOlder {
			if surfErr != nil || used {
				return false
			}
			if taskID, _ := processTaskEnv(parentProc); taskID != "" {
				intermediateTaskIDs = append(intermediateTaskIDs, taskID)
			}
			curPID = parentPID
			curStat = parentStat
			continue
		}

		if surfErr != nil {
			if depth == 0 || !errors.Is(surfErr, fs.ErrPermission) || len(intermediateTaskIDs) > 0 {
				return false
			}
		} else if used {
			return false
		}
		if enteredTaskScope(parentProc, proc) {
			return false
		}
		if len(intermediateTaskIDs) > 0 {
			ancestorTaskID, ok := processTaskEnv(parentProc)
			if !ok {
				return false
			}
			for _, id := range intermediateTaskIDs {
				if id != ancestorTaskID {
					return false
				}
			}
		}
		return true
	}
	return false
}

func isReaperOrRuntime(proc string, stat processStat, cmdline []byte) bool {
	if isReaperOrRuntimeName(stat.comm) {
		return true
	}
	argv := splitNullBytes(cmdline)
	if len(argv) > 0 {
		exe := filepath.Base(argv[0])
		if isReaperOrRuntimeName(exe) {
			return true
		}
		if (exe == "delta-agent" || exe == "platform") && len(argv) >= 2 && argv[1] == "host" {
			return true
		}
	}
	if link, err := os.Readlink(filepath.Join(proc, "exe")); err == nil {
		exe := filepath.Base(strings.TrimSuffix(link, " (deleted)"))
		if isReaperOrRuntimeName(exe) {
			return true
		}
	}
	return isNamespaceInit(proc)
}

func isReaperOrRuntimeName(name string) bool {
	switch name {
	case "systemd", "init", "bwrap", "tini", "dumb-init", "conmon", "s6-svscan", "runit", "herdr":
		return true
	}
	return strings.HasPrefix(name, "containerd-shim")
}

func splitNullBytes(data []byte) []string {
	data = bytes.TrimRight(data, "\x00")
	if len(data) == 0 {
		return nil
	}
	parts := bytes.Split(data, []byte{0})
	out := make([]string, len(parts))
	for i, part := range parts {
		out[i] = string(part)
	}
	return out
}

// isNamespaceInit reports whether proc is PID 1 in its innermost PID namespace,
// which makes it the child reaper for orphans inside that namespace even when
// its host PID is greater than 1.
func isNamespaceInit(proc string) bool {
	data, err := os.ReadFile(filepath.Join(proc, "status"))
	if err != nil {
		return !errors.Is(err, fs.ErrNotExist)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "NSpid:") {
			continue
		}
		fields := strings.Fields(line)
		return len(fields) >= 2 && fields[len(fields)-1] == "1"
	}
	return false
}

func processTaskEnv(proc string) (string, bool) {
	environ, err := os.ReadFile(filepath.Join(proc, "environ"))
	if err != nil {
		return "", false
	}
	for _, entry := range strings.Split(string(environ), "\x00") {
		if v, ok := strings.CutPrefix(entry, "DELTA_AGENT_TASK_ID="); ok && v != "" {
			return v, true
		}
		if v, ok := strings.CutPrefix(entry, "PLATFORM_TASK_ID="); ok && v != "" {
			return v, true
		}
	}
	return "", true
}

func enteredTaskScope(ancestorProc, childProc string) bool {
	childScope := taskScopeInCgroup(processCgroup(childProc))
	if childScope == "" {
		return false
	}
	return taskScopeInCgroup(processCgroup(ancestorProc)) != childScope
}

func processCgroup(proc string) string {
	data, err := os.ReadFile(filepath.Join(proc, "cgroup"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if cg, ok := strings.CutPrefix(line, "0::"); ok {
			return strings.TrimSpace(cg)
		}
	}
	return ""
}

func taskScopeInCgroup(cg string) string {
	for _, part := range strings.Split(cg, "/") {
		if (strings.HasPrefix(part, "delta-agent-task-") || strings.HasPrefix(part, "platform-task-")) &&
			strings.HasSuffix(part, ".scope") {
			return part
		}
	}
	return ""
}

// processStartedBefore compares /proc's boot-relative clock ticks with the
// session's wall-clock start. Linux exposes USER_HZ as 100 for these ticks.
// btime and starttime have whole-second/whole-tick precision, so require the
// upper bound of the process start to predate the session rather than guessing
// when both fall in the same second.
func processStartedBefore(procRoot string, startTicks int64, sessionStartedAt time.Time) bool {
	if startTicks < 0 || sessionStartedAt.IsZero() {
		return false
	}
	data, err := os.ReadFile(filepath.Join(procRoot, "stat"))
	if err != nil {
		return false
	}
	var bootSeconds int64
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "btime" {
			bootSeconds, err = strconv.ParseInt(fields[1], 10, 64)
			if err != nil {
				return false
			}
			break
		}
	}
	if bootSeconds == 0 {
		return false
	}
	const ticksPerSecond = int64(100)
	startedAt := time.Unix(bootSeconds+startTicks/ticksPerSecond, (startTicks%ticksPerSecond)*int64(time.Second)/ticksPerSecond)
	precisionMargin := time.Second + time.Second/time.Duration(ticksPerSecond)
	return startedAt.Add(precisionMargin).Before(sessionStartedAt)
}

func pathWithin(path, dir string) bool {
	path = strings.TrimSuffix(path, " (deleted)")
	path = filepath.Clean(path)
	return path == dir || strings.HasPrefix(path, dir+string(os.PathSeparator))
}
