package checkrun

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// A check run as the agent user starts through sudo, which leads a session
// and process group of its own (Process.Session) and keeps a command it runs
// without a pty in that group. This process's user cannot signal the
// account's processes, and sudo relays SIGTERM to its one child only and
// cannot relay SIGKILL. So a timeout or a cancel runs kill as the agent
// user, through the sudo rule the check starts with (AgentStop): on sudo's
// process group and the group of every process below sudo (a test runner's
// browser started with setsid has its own), and of what an earlier pass
// found that still runs with the same start time (it left the tree when its
// parent died). After a normal exit what is left of sudo's group is killed
// the same way. Being the account's own processes, the check can escape that
// only as far as the agent itself could: its processes keep only the agent
// user's rights. In a scope the cgroup's kill comes first (scope.go).

const (
	// AgentKillScript sends signal $1 to the remaining arguments: -pgid for
	// a process group, a pid for one process. A target that is gone already
	// is not an error.
	AgentKillScript = `sig=$1; shift; kill -s "$sig" -- "$@" 2>/dev/null; exit 0`
	// agentKillTimeout bounds one kill run as the agent user.
	agentKillTimeout = 15 * time.Second
	// DefaultProcRoot is the proc file system.
	DefaultProcRoot = "/proc"
)

// AgentStop stops one check run as the agent user (Process.Signal). It is
// called from the check's own goroutine only.
type AgentStop struct {
	// Sudo and User run kill as the account: Sudo -n -u User.
	Sudo, User string
	// Env is sudo's whole environment: the terminal and locale variables
	// and PATH, nothing a looser sudoers env_keep could pass on.
	Env []string
	// ProcRoot is the proc file system ("" for DefaultProcRoot).
	ProcRoot string
	// Log, when set, is told of a kill that failed.
	Log *slog.Logger
	// seen is every process an earlier pass signalled, pid → start time.
	seen map[int]string
}

// Signal sends SIGTERM, or SIGKILL when kill is set, to the check's
// processes, as the agent user.
func (s *AgentStop) Signal(pid int, kill, exited bool) error {
	targets := s.targets(pid, exited)
	if len(targets) == 0 {
		return nil
	}
	sig := "TERM"
	if kill {
		sig = "KILL"
	}
	err := s.kill(sig, targets)
	if err != nil && s.Log != nil {
		s.Log.Warn("checks: stop as the agent user", "agent_user", s.User, "signal", sig, "err", err)
	}
	return err
}

// targets are the kill arguments for the check started as pid: -pgid for
// the process group of each process found. Before pid has exited, they are
// pid's own group and every process below it; after, what is still in pid's
// group. Processes an earlier pass found are added while they run with the
// start time seen then. Every group found is the check's: pid leads a
// session of its own, a process can join a group only in its own session,
// and one that started a new session leads that session's first group.
func (s *AgentStop) targets(pid int, exited bool) []string {
	if s.seen == nil {
		s.seen = map[int]string{}
	}
	root := s.ProcRoot
	if root == "" {
		root = DefaultProcRoot
	}
	procs, ok := readProcTable(root)
	groups := map[int]bool{}
	pids := map[int]procEntry{}
	if !exited {
		// sudo itself is in its group, so the group exists. Without /proc
		// it is all that can be found.
		groups[pid] = true
		children := map[int][]int{}
		for p, e := range procs {
			children[e.ppid] = append(children[e.ppid], p)
		}
		queue := []int{pid}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			for _, c := range children[cur] {
				if _, done := pids[c]; !done && c != pid {
					pids[c] = procs[c]
					queue = append(queue, c)
				}
			}
		}
	} else if !ok {
		groups[pid] = true
	}
	for p, start := range s.seen {
		if e, live := procs[p]; live && e.start == start {
			pids[p] = e
		} else if ok {
			delete(s.seen, p)
		}
	}
	for _, e := range procs {
		if e.pgid == pid {
			groups[pid] = true
			break
		}
	}
	for p, e := range pids {
		s.seen[p] = e.start
		groups[e.pgid] = true
	}
	var gs, ps []int
	for g := range groups {
		if g > 1 {
			gs = append(gs, g)
		}
	}
	for p, e := range pids {
		// A group that cannot be named (0, or init's) is not the check's:
		// signal the process alone.
		if p > 1 && e.pgid <= 1 {
			ps = append(ps, p)
		}
	}
	sort.Ints(gs)
	sort.Ints(ps)
	out := make([]string, 0, len(gs)+len(ps))
	for _, g := range gs {
		out = append(out, "-"+strconv.Itoa(g))
	}
	for _, p := range ps {
		out = append(out, strconv.Itoa(p))
	}
	return out
}

// kill runs kill -s sig on targets as the agent user, through the sudo rule
// a check starts with.
func (s *AgentStop) kill(sig string, targets []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), agentKillTimeout)
	defer cancel()
	args := append([]string{"-n", "-u", s.User, "--",
		"/bin/sh", "-c", AgentKillScript, "platform-check-kill", sig}, targets...)
	cmd := exec.CommandContext(ctx, s.Sudo, args...)
	cmd.Dir = "/"
	cmd.Env = append([]string{}, s.Env...)
	cmd.WaitDelay = WaitDelay
	SetSession(cmd)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	if msg := ClipOutput(out); msg != "" {
		return fmt.Errorf("kill as agent user %s: %v: %s", s.User, err, msg)
	}
	return fmt.Errorf("kill as agent user %s: %v", s.User, err)
}

// ClipOutput is a command's output trimmed to its first 500 bytes.
func ClipOutput(out []byte) string {
	msg := strings.TrimSpace(string(out))
	if len(msg) > 500 {
		msg = msg[:500] + "…"
	}
	return msg
}

// procEntry is one process in /proc: its parent, its process group and its
// start time (clock ticks since boot).
type procEntry struct {
	ppid, pgid int
	start      string
}

// readProcTable reads every process's stat line under root. ok is false
// when the process list cannot be read at all (no /proc).
func readProcTable(root string) (map[int]procEntry, bool) {
	ents, err := os.ReadDir(root)
	if err != nil {
		return nil, false
	}
	out := make(map[int]procEntry, len(ents))
	for _, ent := range ents {
		pid, err := strconv.Atoi(ent.Name())
		if err != nil || pid <= 0 {
			continue
		}
		b, err := os.ReadFile(filepath.Join(root, ent.Name(), "stat"))
		if err != nil {
			continue
		}
		// The command name may hold spaces and ") ": count from the last ")".
		i := bytes.LastIndexByte(b, ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(string(b[i+1:]))
		// f[0] is field 3 (state), f[1] the ppid, f[2] the pgrp, f[19] the
		// start time (field 22).
		if len(f) < 20 {
			continue
		}
		ppid, err1 := strconv.Atoi(f[1])
		pgid, err2 := strconv.Atoi(f[2])
		if err1 != nil || err2 != nil {
			continue
		}
		out[pid] = procEntry{ppid: ppid, pgid: pgid, start: f[19]}
	}
	return out, true
}
