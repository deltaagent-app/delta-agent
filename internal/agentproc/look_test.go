package agentproc

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/herdr"
)

// procTree writes a /proc and a cgroup2 tree: every process in one scope
// whose memory.events records oom kills.
type procTree struct {
	t            *testing.T
	proc, cgroot string
}

const treeScope = "deltaagent.slice/deltaagent-tasks.slice/delta-agent-task-tsk_s-run_s.scope"

func newProcTree(t *testing.T, oomKills int) *procTree {
	root := t.TempDir()
	p := &procTree{t: t, proc: filepath.Join(root, "proc"), cgroot: filepath.Join(root, "cgroup")}
	p.write(filepath.Join(p.cgroot, filepath.FromSlash(treeScope), "memory.events"), fmt.Sprintf("oom 0\noom_kill %d\n", oomKills))
	return p
}

func (p *procTree) write(path, body string) {
	p.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		p.t.Fatal(err)
	}
}

// add writes pid with its start time, argv and children.
func (p *procTree) add(pid int, start string, argv []string, children ...int) {
	dir := filepath.Join(p.proc, strconv.Itoa(pid))
	p.write(filepath.Join(dir, "cmdline"), strings.Join(argv, "\x00")+"\x00")
	p.write(filepath.Join(dir, "stat"), fmt.Sprintf("%d (%s) S 1 %d %d 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 %s 0 0\n",
		pid, filepath.Base(argv[0]), pid, pid, start))
	p.write(filepath.Join(dir, "cgroup"), "0::/"+treeScope+"\n")
	var kids []string
	for _, c := range children {
		kids = append(kids, strconv.Itoa(c))
	}
	p.write(filepath.Join(dir, "task", strconv.Itoa(pid), "children"), strings.Join(kids, " "))
}

// One look finds the TUI among the pane's processes and its server among
// the TUI's children, keeps to that TUI while it runs, asks for the pane
// once it is gone, and reads the scope's OOM kills only while the TUI runs
// without a server.
func TestLookServer(t *testing.T) {
	const bin = "/home/u/.opencode/bin/opencode"
	p := newProcTree(t, 2)
	p.add(100, "1000", []string{bin, "--standalone"}, 101)
	p.add(101, "1001", []string{bin, "serve", "--stdio"})
	info := &herdr.ProcessInfo{ForegroundProcesses: []herdr.Process{
		{PID: 101, Argv: []string{bin, "serve", "--stdio"}},
		{PID: 100, Argv: []string{bin, "--standalone"}},
	}}

	if l := LookServer(p.proc, p.cgroot, 0, "", nil, "opencode", "serve"); !l.NeedPane || l.Agent != 0 {
		t.Fatalf("no agent and no pane: %+v, want NeedPane", l)
	}
	l := LookServer(p.proc, p.cgroot, 0, "", info, "opencode", "serve")
	want := ServerLook{Agent: 100, AgentStart: "1000", ChildrenRead: true, Server: 101, OOMKills: -1}
	if l != want {
		t.Fatalf("healthy run: %+v, want %+v", l, want)
	}
	// The server is gone: the TUI found earlier is kept without the pane,
	// and the scope's kill count comes along.
	p.add(100, "1000", []string{bin, "--standalone"})
	l = LookServer(p.proc, p.cgroot, 100, "1000", nil, "opencode", "serve")
	want = ServerLook{Agent: 100, AgentStart: "1000", ChildrenRead: true, OOMKills: 2}
	if l != want {
		t.Fatalf("server gone: %+v, want %+v", l, want)
	}
	// Another process took the pid: not the TUI watched, so ask for the pane.
	if l := LookServer(p.proc, p.cgroot, 100, "999", nil, "opencode", "serve"); !l.NeedPane {
		t.Fatalf("reused pid: %+v, want NeedPane", l)
	}
	// No TUI among the pane's processes.
	if l := LookServer(p.proc, p.cgroot, 0, "", &herdr.ProcessInfo{}, "opencode", "serve"); l != (ServerLook{OOMKills: -1}) {
		t.Fatalf("empty pane: %+v", l)
	}
	if n := OOMKills(p.proc, p.cgroot, 4242); n != -1 {
		t.Fatalf("OOM kills of a process that is not there = %d, want -1", n)
	}
}

func TestFindAgentEmptyCmd(t *testing.T) {
	info := herdr.ProcessInfo{ForegroundProcesses: []herdr.Process{
		{PID: 42, Argv: []string{"/usr/local/bin/claude", ""}},
	}}
	if got := FindAgent(t.TempDir(), info, "claude", ""); got != 42 {
		t.Fatalf("FindAgent empty cmd = %d, want 42", got)
	}
}
