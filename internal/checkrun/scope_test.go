//go:build unix

package checkrun

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// A report that does not name the check's own unit, or a cgroup without
// cgroup.kill, never yields a path to kill: a stop must not reach the
// caller's own cgroup.
func TestScopeCgroupKillOnlyForOwnUnit(t *testing.T) {
	root := t.TempDir()
	unit := "delta-agent-check-tsk_a-chr_1.scope"
	other := "delta-agent-check-tsk_a-chr_2.scope"
	own := filepath.Join(root, "user.slice", "platform.slice", unit)
	server := filepath.Join(root, "user.slice", "app.slice", "platform.service")
	bare := filepath.Join(root, "user.slice", "platform.slice", other)
	for _, dir := range []string{own, server, bare} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{own, server} {
		if err := os.WriteFile(filepath.Join(dir, "cgroup.kill"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ report, unit, want string }{
		{"0::/user.slice/platform.slice/" + unit + "\n", unit, filepath.Join(own, "cgroup.kill")},
		{"12:memory:/x\n0::/user.slice/platform.slice/" + unit + "\n", unit, filepath.Join(own, "cgroup.kill")},
		{"0::/user.slice/app.slice/platform.service\n", unit, ""},
		{"0::/user.slice/platform.slice/" + unit + "/../../app.slice/platform.service\n", unit, ""},
		{"0::/user.slice/platform.slice/" + other + "\n", other, ""},
		{"", unit, ""},
	} {
		if got := scopeCgroupKill(tc.report, tc.unit, root); got != tc.want {
			t.Errorf("scopeCgroupKill(%q) = %q, want %q", tc.report, got, tc.want)
		}
	}
	// A cgroup that is gone (emptied and collected) needs no kill.
	w := &scopeWatch{unit: unit, done: make(chan struct{}), kill: filepath.Join(root, "gone", "cgroup.kill")}
	close(w.done)
	if handled, err := w.killAll(); !handled || err != nil {
		t.Errorf("killAll on a removed cgroup = %v, %v; want handled", handled, err)
	}
	// One not reported yet is left to the old stop.
	w = &scopeWatch{unit: unit, done: make(chan struct{})}
	if handled, err := w.killAll(); handled || err != nil {
		t.Errorf("killAll before the report = %v, %v; want not handled", handled, err)
	}
}

// fakeScope is a stand-in for systemd-run --scope: it reports a fake cgroup
// named after the unit on fd 3, as the server's prelude does, then execs
// the command after it. Its cgroup.kill is an empty file under root.
func fakeScope(t *testing.T, root, unit string) []string {
	t.Helper()
	cg := filepath.Join(root, "fake.slice", unit)
	if err := os.MkdirAll(cg, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cg, "cgroup.kill"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	prelude := "printf '0::/fake.slice/%s\\n' \"$0\" >&3; exec 3>&-; exec \"$@\""
	return []string{"/bin/sh", "-c", prelude, unit}
}

// A check in a scope is stopped through its cgroup: a timeout, and the exit
// of one that left a child behind, write 1 to the scope's cgroup.kill; the
// process group is killed as well, so nothing is left either way.
// A check's own cgroup (no systemd to collect it) is removed once its
// processes are gone, never while one is left, and never one whose report
// did not name the check's unit.
func TestScopeRemoveWaitsForEmpty(t *testing.T) {
	var removed []string
	old := removeCgroup
	t.Cleanup(func() { removeCgroup = old })
	removeCgroup = func(dir string) error { removed = append(removed, dir); return nil }

	dir := filepath.Join(t.TempDir(), "delta-agent-check-tsk_a-chr_1.scope")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	procs := filepath.Join(dir, "cgroup.procs")
	if err := os.WriteFile(procs, []byte("4242\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	w := &scopeWatch{unit: filepath.Base(dir), done: make(chan struct{}), kill: filepath.Join(dir, "cgroup.kill")}
	close(w.done)
	w.remove(100 * time.Millisecond)
	if len(removed) != 0 {
		t.Fatalf("removed a cgroup that still holds a process: %q", removed)
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = os.WriteFile(procs, nil, 0o644)
	}()
	w.remove(5 * time.Second)
	if len(removed) != 1 || removed[0] != dir {
		t.Fatalf("removed = %q, want %s once it emptied", removed, dir)
	}
	unknown := &scopeWatch{unit: "x.scope", done: make(chan struct{})}
	close(unknown.done)
	unknown.remove(time.Second)
	if len(removed) != 1 {
		t.Fatalf("removed an unreported cgroup: %q", removed)
	}
}

func TestRunProcessKillsItsScope(t *testing.T) {
	root := t.TempDir()
	dir := t.TempDir()
	unit := "delta-agent-check-tsk_s-chr_1.scope"
	argv := append(fakeScope(t, root, unit), "sh", "-c", "sleep 30 & echo $! > child.pid; wait")
	res := RunProcess(context.Background(), Process{
		Argv: argv, Env: Environ(), Cwd: dir, ScopeUnit: unit, CgroupRoot: root, KillWait: time.Second,
	}, 300*time.Millisecond, 1<<10)
	if res.Status != model.CheckTimeout {
		t.Fatalf("result = %+v", res)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "fake.slice", unit, "cgroup.kill")); string(b) != "1" {
		t.Fatalf("cgroup.kill = %q, want 1", b)
	}
	if !pidGone(t, filepath.Join(dir, "child.pid")) {
		t.Fatal("the timed-out check's child is still running")
	}

	unit = "delta-agent-check-tsk_s-chr_2.scope"
	argv = append(fakeScope(t, root, unit), "sh", "-c", "(sleep 30 & echo $! > left.pid); exit 0")
	res = RunProcess(context.Background(), Process{
		Argv: argv, Env: Environ(), Cwd: dir, ScopeUnit: unit, CgroupRoot: root,
	}, time.Minute, 1<<10)
	if res.Status != model.CheckPassed {
		t.Fatalf("result = %+v", res)
	}
	if b, _ := os.ReadFile(filepath.Join(root, "fake.slice", unit, "cgroup.kill")); string(b) != "1" {
		t.Fatalf("cgroup.kill after the exit = %q, want 1", b)
	}
	if !pidGone(t, filepath.Join(dir, "left.pid")) {
		t.Fatal("a background child outlived its check")
	}
}

// A check run as another account is stopped through AgentStop: kill runs
// through sudo on the check's process group with only the environment it
// was given, after SIGTERM's grace a SIGKILL pass follows, and a child that
// left the group (setsid) is found below the check and killed too.
func TestAgentStopKillsTheTreeThroughSudo(t *testing.T) {
	setsid := "setsid"
	if _, err := exec.LookPath(setsid); err != nil {
		// macOS has no setsid command, but it has Perl.
		if _, err := exec.LookPath("perl"); err != nil {
			t.Skip("neither setsid nor perl is installed")
		}
		setsid = "perl -MPOSIX -e 'POSIX::setsid(); exec @ARGV'"
	}
	dir := t.TempDir()
	calls := filepath.Join(dir, "calls")
	sudo := filepath.Join(dir, "sudo")
	// A sudo that logs its arguments and environment, then runs the
	// command after -- as this user.
	script := "#!/bin/sh\nprintf '%s|%s\\n' \"$*\" \"${SECRET:-}\" >>" + calls + "\n" +
		"while [ $# -gt 0 ]; do case \"$1\" in --) shift; break;; -u) shift 2;; *) shift;; esac; done\nexec \"$@\"\n"
	if err := os.WriteFile(sudo, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SECRET", "operator")
	stop := &AgentStop{Sudo: sudo, User: "platform-agent", Env: []string{"PATH=" + os.Getenv("PATH")}}
	command := "trap '' TERM; " + setsid + " sh -c 'trap \"\" TERM; echo $$ > escaped.pid; sleep 30' & sleep 30"
	res := RunProcess(context.Background(), Process{
		Argv: []string{"sh", "-c", command}, Env: Environ(), Cwd: dir, Session: true,
		Signal: stop.Signal, KillWait: 2 * time.Second,
	}, 500*time.Millisecond, 1<<10)
	if res.Status != model.CheckTimeout || strings.Contains(res.Reason, "could not be stopped") {
		t.Fatalf("result = %+v", res)
	}
	if !pidGone(t, filepath.Join(dir, "escaped.pid")) {
		t.Fatal("the child that left the check's group is still running")
	}
	raw, _ := os.ReadFile(calls)
	log := string(raw)
	for _, want := range []string{"platform-check-kill TERM -", "platform-check-kill KILL -"} {
		if !strings.Contains(log, want) {
			t.Errorf("sudo calls lack %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "|operator") {
		t.Errorf("a kill passed this process's environment to sudo:\n%s", log)
	}
}
