//go:build unix

package orchestrator

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/agentproc"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/model"
)

const testToolKey = toolGatewayPrefix + "0123456789abcdef"

// Where nothing can limit a program it does not start, and the Connections
// page says why. In a container, and with limits switched off, it does.
func TestToolProgramWithoutScope(t *testing.T) {
	ctx := context.Background()
	o, _, _ := newPhase3Test(t, func(c *config.Config) { c.Storage.DataDir = t.TempDir() })
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir()) // no user manager
	if runtime.GOOS == "linux" {
		stubTaskBoundTree(t, "/platform/server", false) // no cgroup of its own
	}
	p, err := o.st.CreateProject(ctx, model.Project{Name: "One", Path: newGitRepo(t)})
	if err != nil {
		t.Fatal(err)
	}
	c := mustCreateConnection(t, o, ConnectionInput{Name: ptr("files"), Kind: ptr("mcp"), Transport: ptr("stdio"), Command: ptr("sh")})

	if l, err := o.prepareToolLimit(ctx, *c, testToolKey); err == nil || l != nil || err.Error() != whyNoToolLimit {
		t.Fatalf("prepareToolLimit = %+v, %v", l, err)
	}
	list, err := o.ConnectionTools(ctx, p.ID, c.ID)
	if err != nil || list.Unavailable != whyNoToolLimit || list.UnavailableCode != "no_memory_limit" {
		t.Fatalf("ConnectionTools = %+v, %v", list, err)
	}
	if _, err := o.RefreshConnectionTools(ctx, p.ID, c.ID); err == nil || !strings.Contains(err.Error(), "no way to limit its memory") {
		t.Errorf("RefreshConnectionTools = %v", err)
	}
	if o.tools.programs != 0 || len(o.tools.scopes) != 0 {
		t.Errorf("a program is counted: %d, %v", o.tools.programs, o.tools.scopes)
	}

	setConfig(o, func(c *config.Config) { c.TaskScope.Enabled = boolp(false) })
	if l, err := o.prepareToolLimit(ctx, *c, testToolKey); err != nil || l != nil {
		t.Errorf("with limits off: %+v, %v", l, err)
	}
	if why := o.sandboxUnavailable(ctx, p.ID, *c); why != "" {
		t.Errorf("with limits off: %s", why)
	}
	setConfig(o, func(c *config.Config) { c.TaskScope.Enabled, c.Container.Enabled = nil, true })
	if why := o.sandboxUnavailable(ctx, p.ID, *c); why != "" {
		t.Errorf("in a container: %s", why)
	}
}

// The scope has the limits of [task_scope], and neither its command line nor
// what systemd is told holds a value of the connection.
func TestToolLimitScope(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd scopes are Linux only")
	}
	ctx := context.Background()
	stubTaskScopeRuntime(t)
	stubTaskScopeLookPath(t)
	o, _, _ := newPhase3Test(t, func(c *config.Config) { c.Storage.DataDir = t.TempDir() })
	c := model.Connection{ID: "con_1", Name: "files", Command: "secret-command", Env: map[string]string{"FILES_KEY": "the-value"}}
	l, err := o.prepareToolLimit(ctx, c, testToolKey)
	if err != nil {
		t.Fatal(err)
	}
	const unit = "delta-agent-mcp-0123456789abcdef.scope"
	argv := strings.Join(l.before, " ")
	for _, want := range []string{" --user --scope ", " --unit " + unit + " ", " --slice deltaagent-tasks.slice ", " MemoryMax=6G ", " MemorySwapMax=1G ", "--description"} {
		if !strings.Contains(argv, want) {
			t.Errorf("no %q in %q", want, argv)
		}
	}
	for _, never := range []string{"MemoryHigh", "FILES_KEY", "the-value", "secret-command"} {
		if strings.Contains(argv, never) || strings.Contains(strings.Join(l.env, " "), never) {
			t.Errorf("%q in %q, %q", never, argv, l.env)
		}
	}
	if !slices.Equal(l.env, []string{"XDG_RUNTIME_DIR=" + os.Getenv("XDG_RUNTIME_DIR")}) || l.before[len(l.before)-1] != "--" {
		t.Errorf("env %q, argv %q", l.env, argv)
	}
	if b := l.box(); b.Unit != unit || b.Join != "" || b.OOMScoreAdjust != 500 {
		t.Errorf("box = %+v", b)
	}
	mark := o.toolScopeMark(unit)
	if raw, err := os.ReadFile(mark); err != nil || string(raw) != mark+"\n" || !o.tools.scopes[unit] {
		t.Errorf("mark = %q, %v", raw, err)
	}
	// A live program's scope is not the sweep's.
	o.sweepToolScopes(ctx, time.Now())
	if _, err := os.Stat(mark); err != nil {
		t.Error("the sweep took the mark of a live program")
	}
	l.end()
	if _, err := os.Stat(mark); err == nil || o.tools.scopes[unit] {
		t.Error("the scope is not forgotten")
	}
	c.Env = map[string]string{"SYSTEMD_LOG_LEVEL": "debug"}
	if _, err := o.prepareToolLimit(ctx, c, testToolKey); err == nil || !strings.Contains(err.Error(), "SYSTEMD_LOG_LEVEL") {
		t.Errorf("a variable that steers systemd-run: %v", err)
	}
}

// A cgroup of Delta Agent's own whose limit cannot be written starts nothing.
func TestToolLimitOwnCgroupFailsClosed(t *testing.T) {
	o, _, l := newLeftoverTest(t)
	limit, err := o.prepareToolLimit(context.Background(), model.Connection{ID: "con_1"}, testToolKey)
	if err == nil || limit != nil || !strings.Contains(err.Error(), "limit its memory") {
		t.Fatalf("prepareToolLimit = %+v, %v", limit, err)
	}
	if left, _ := os.ReadDir(l.dir("")); slices.ContainsFunc(left, func(e os.DirEntry) bool { return strings.HasPrefix(e.Name(), toolScopePrefix) }) {
		t.Errorf("a cgroup is left: %v", left)
	}
	if marks, _ := os.ReadDir(o.toolScopeMarks()); len(marks) > 0 {
		t.Errorf("a mark is left: %v", marks)
	}
}

// The sweep ends what an earlier server's programs left, and nothing that this
// data directory has no mark of.
func TestSweepToolScopes(t *testing.T) {
	o, _, l := newLeftoverTest(t)
	ours, copied, unmarked := toolScopePrefix+"1111111111111111.scope", toolScopePrefix+"2222222222222222.scope", toolScopePrefix+"3333333333333333.scope"
	writeTestFile(t, o.toolScopeMark(ours), o.toolScopeMark(ours)+"\n")
	writeTestFile(t, o.toolScopeMark(copied), filepath.Join(t.TempDir(), copied)+"\n")
	task := taskScopeUnit("tsk_x", "run_x")
	writeTestFile(t, o.toolScopeMark(task), o.toolScopeMark(task)+"\n")
	ended := map[string]func() bool{}
	for _, unit := range []string{ours, copied, unmarked, task} {
		ended[unit] = l.leave(unit)
	}
	o.sweepToolScopes(context.Background(), time.Now())
	for unit, over := range ended {
		if over() != (unit == ours) {
			t.Errorf("%s ended = %t", unit, over())
		}
	}
	if _, err := os.Stat(o.toolScopeMark(ours)); err == nil {
		t.Error("the mark of an ended scope is left")
	}
}

// What the agent reads is what the kernel counted.
func TestToolLimitWhy(t *testing.T) {
	killed := exec.Command("sh", "-c", "kill -9 $$").Run()
	failed := exec.Command("sh", "-c", "exit 137").Run()
	for name, c := range map[string]struct {
		seen agentproc.OOMEvents
		exit error
		told bool
		want string
	}{
		"at its limit":          {seen: agentproc.OOMEvents{Limit: 1, Kills: 2}, exit: killed, want: "used more memory than its limit of 6G"},
		"the machine's memory":  {seen: agentproc.OOMEvents{Kills: 1}, exit: killed, want: "this machine ran out of memory"},
		"counts gone":           {exit: killed, want: "most likely"},
		"killed by Delta Agent": {exit: killed, told: true},
		"its own failure":       {exit: failed},
		"ended":                 {},
	} {
		l := &toolLimit{max: "6G", cancel: func() {}, watched: make(chan struct{}), seen: c.seen}
		close(l.watched)
		if err := l.why(c.exit, c.told); (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// In a container the engine says it, and Podman may have missed it.
func TestContainerToolWhy(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	killed := exec.Command("sh", "-c", "exit 137").Run()
	failed := exec.Command("sh", "-c", "exit 1").Run()
	for name, c := range map[string]struct {
		engine, says, limit string
		exit                error
		told                bool
		want                string
	}{
		"at its limit":           {engine: container.Docker, says: "echo true", limit: "6G", exit: killed, want: "used more memory than its limit of 6G"},
		"a process of it":        {engine: container.Docker, says: "echo true", limit: "6G", exit: failed, want: "used more memory than its limit of 6G"},
		"no answer, then closed": {engine: container.Docker, says: "echo true", limit: "6G", exit: killed, told: true, want: "used more memory than its limit of 6G"},
		"without a limit":        {engine: container.Docker, says: "echo true", exit: killed, want: "this machine ran out of memory"},
		"Podman missed it":       {engine: container.Podman, says: "echo false", limit: "6G", exit: killed, want: "most likely"},
		"container gone":         {engine: container.Docker, says: "exit 1", limit: "6G", exit: killed, want: "most likely"},
		"killed by another":      {engine: container.Docker, says: "echo false", limit: "6G", exit: killed},
		"killed by Delta Agent":  {engine: container.Podman, says: "echo false", limit: "6G", exit: killed, told: true},
		"its own failure":        {engine: container.Podman, says: "echo false", limit: "6G", exit: failed},
		"ended":                  {engine: container.Podman, says: "echo false", limit: "6G"},
	} {
		binary := filepath.Join(t.TempDir(), c.engine)
		if err := os.WriteFile(binary, []byte("#!/bin/sh\n"+c.says+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		err := o.containerToolWhy(container.Runtime{Name: c.engine, Binary: binary}, "x", c.limit, c.exit, c.told)
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want %q", name, err, c.want)
		}
	}
}

// A program that fails again and again starts less and less often; one that
// ran for a while, or whose connection changed, starts at once.
func TestToolHolds(t *testing.T) {
	o, _, _ := newPhase3Test(t, nil)
	g, now := &o.tools, time.Now()
	g.sweeping = true // no sweep beside this test
	key, conn := linkKey{"run_1", "con_1"}, model.Connection{ID: "con_1", Command: "a"}
	link := &toolLink{conn: conn, program: &toolProgram{started: now}}
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.heldLocked(key, conn, now); err != nil {
		t.Fatal(err)
	}
	for i, want := range []time.Duration{0, 10 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute, 5 * time.Minute} {
		if got := o.failedProgramLocked(key, link, now); got != want {
			t.Errorf("failure %d: wait %s, want %s", i+1, got, want)
		}
		if err := g.heldLocked(key, conn, now.Add(max(0, want-time.Millisecond))); (err != nil) != (want > 0) {
			t.Errorf("failure %d: held = %v", i+1, err)
		}
		if err := g.heldLocked(key, conn, now.Add(want)); err != nil {
			t.Errorf("failure %d, after the wait: %v", i+1, err)
		}
	}
	if err := g.heldLocked(linkKey{"run_2", "con_1"}, conn, now); err != nil {
		t.Errorf("another run waits too: %v", err)
	}
	if got := o.failedProgramLocked(key, link, now.Add(toolHoldForget)); got != 0 {
		t.Errorf("after a long run: wait %s", got)
	}
	o.failedProgramLocked(key, link, now)
	if err := g.heldLocked(key, model.Connection{ID: "con_1", Command: "b"}, now); err != nil || g.holds[key] != nil {
		t.Errorf("a changed connection waits: %v", err)
	}
}
