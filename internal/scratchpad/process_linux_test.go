//go:build linux

package scratchpad

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type fakeProcSpec struct {
	pid        int
	comm       string
	state      byte
	ppid       int
	sid        int
	tty        int
	startTicks int64
	cmdline    string
	environ    string
	cgroup     string
	status     string
}

func fakeProcessWithSpec(t *testing.T, root string, boot int64, spec fakeProcSpec) string {
	t.Helper()
	if spec.comm == "" {
		spec.comm = "worker with spaces"
	}
	if spec.state == 0 {
		spec.state = 'S'
	}
	if spec.ppid == 0 {
		spec.ppid = 1
	}
	if spec.sid == 0 {
		spec.sid = 3
	}
	dir := filepath.Join(root, strconv.Itoa(spec.pid))
	if err := os.MkdirAll(filepath.Join(dir, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	stat := fmt.Sprintf("%d (%s) %c %d 2 %d %d 5 6 7 8 9 10 11 12 13 14 15 16 17 18 %d 100 23\n",
		spec.pid, spec.comm, spec.state, spec.ppid, spec.sid, spec.tty, spec.startTicks)
	if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "stat"), []byte(fmt.Sprintf("cpu 1 2 3\nbtime %d\n", boot)), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cmdline"), []byte(spec.cmdline), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "environ"), []byte(spec.environ), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "maps"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if spec.cgroup != "" {
		if err := os.WriteFile(filepath.Join(dir, "cgroup"), []byte("0::"+spec.cgroup+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if spec.status != "" {
		if err := os.WriteFile(filepath.Join(dir, "status"), []byte(spec.status), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"cwd", "root", "exe"} {
		if err := os.Symlink("/", filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func fakeProcess(t *testing.T, root string, pid int, state byte, cmdline string) string {
	t.Helper()
	return fakeProcessWithSpec(t, root, time.Now().Add(-time.Hour).Unix(), fakeProcSpec{
		pid:        pid,
		state:      state,
		ppid:       1,
		sid:        3,
		tty:        4,
		startTicks: 19,
		cmdline:    cmdline,
	})
}

func TestProcessStartedBeforeRequiresClearPrecedence(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "stat"), []byte("cpu 1 2 3\nbtime 1000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// starttime 100 is one second after btime; the coarse-clock upper bound is
	// just after second 1002, so a session in the preceding second must fail closed.
	if processStartedBefore(root, 100, time.Unix(1001, 500_000_000)) {
		t.Fatal("ambiguous same-second start was treated as older")
	}
	if !processStartedBefore(root, 100, time.Unix(1002, 500_000_000)) {
		t.Fatal("clearly older process was not accepted")
	}
}

func TestProcessUsesCommandLineSession(t *testing.T) {
	proc := fakeProcess(t, t.TempDir(), 123, 'S', "claude\x00--resume\x00"+testSession+"\x00")
	used, err := processUses(context.Background(), proc, "/tmp/scratch", testSession)
	if err != nil || !used {
		t.Fatalf("used = %t, err = %v", used, err)
	}
}

func TestProcessUsesOpenFile(t *testing.T) {
	root := t.TempDir()
	proc := fakeProcess(t, root, 124, 'S', "")
	dir := filepath.Join(root, "scratch")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "render.mov")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, filepath.Join(proc, "fd", "9")); err != nil {
		t.Fatal(err)
	}
	used, err := processUses(context.Background(), proc, dir, testSession)
	if err != nil || !used {
		t.Fatalf("used = %t, err = %v", used, err)
	}
}

func TestProcessUsesIgnoresZombies(t *testing.T) {
	proc := fakeProcess(t, t.TempDir(), 125, 'Z', "")
	used, err := processUses(context.Background(), proc, "/tmp/scratch", testSession)
	if err != nil || used {
		t.Fatalf("used = %t, err = %v", used, err)
	}
}

func TestProcessUsesFailsClosedOnUnreadableSurface(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read mode-000 proc fixtures")
	}
	proc := fakeProcess(t, t.TempDir(), 126, 'S', "")
	if err := os.Chmod(filepath.Join(proc, "fd"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := processUses(context.Background(), proc, "/tmp/scratch", testSession); err == nil {
		t.Fatal("unreadable fd directory was treated as proof of no use")
	}
}

func TestProcessUsesPermissionRefusalDependsOnSessionStart(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read mode-000 proc fixtures")
	}
	proc := fakeProcess(t, t.TempDir(), 127, 'S', "")
	if err := os.Chmod(filepath.Join(proc, "environ"), 0); err != nil {
		t.Fatal(err)
	}
	used, err := processUsesSince(context.Background(), proc, "/tmp/scratch", testSession, time.Now().Add(-30*time.Minute))
	if err != nil || used {
		t.Fatalf("older process: used = %t, err = %v", used, err)
	}
	used, err = processUsesSince(context.Background(), proc, "/tmp/scratch", testSession, time.Now().Add(-2*time.Hour))
	if err == nil || used {
		t.Fatalf("newer process: used = %t, err = %v; want fail-closed error", used, err)
	}
}

func TestProcessUsesMappedPathWithSpacesAndDeletedSuffix(t *testing.T) {
	for _, mapped := range []string{
		"/tmp/claude-1000/project with spaces/session/render.mov",
		"/tmp/claude-1000/project with spaces/session/render.mov (deleted)",
	} {
		t.Run(mapped, func(t *testing.T) {
			proc := fakeProcess(t, t.TempDir(), 128, 'S', "")
			dir := "/tmp/claude-1000/project with spaces/session"
			line := fmt.Sprintf("7f00-7f01 r-xp 00000000 08:01 42 %s\n", mapped)
			if err := os.WriteFile(filepath.Join(proc, "maps"), []byte(line), 0o644); err != nil {
				t.Fatal(err)
			}
			used, err := processUses(context.Background(), proc, dir, testSession)
			if err != nil || !used {
				t.Fatalf("used = %t, err = %v", used, err)
			}
		})
	}
}

func TestProcessUsesRealUninspectableHelper(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read a non-dumpable helper's environ")
	}
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(os.Args[0], "-test.run=^TestScratchpadUninspectableHelper$")
	cmd.Dir = "/"
	cmd.Env = append(os.Environ(), "PLATFORM_SCRATCHPAD_HELPER_READY="+ready)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Skipf("start helper: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	deadline := time.Now().Add(testWaitBound(t))
	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("helper did not become ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	proc := fmt.Sprintf("/proc/%d", cmd.Process.Pid)
	if _, err := os.ReadFile(filepath.Join(proc, "environ")); !os.IsPermission(err) {
		t.Fatalf("helper environ error = %v, want permission denied", err)
	}
	if used, err := processUsesSince(context.Background(), proc, t.TempDir(), testSession, time.Unix(1, 0)); err == nil || used {
		t.Fatalf("newer helper: used = %t, err = %v; want fail-closed error", used, err)
	}
	// /proc start times and btime have coarse precision. Let the helper become
	// unambiguously older than the session threshold before using the fallback.
	time.Sleep(1500 * time.Millisecond)
	used, err := processUsesSince(context.Background(), proc, t.TempDir(), testSession, time.Now())
	if err != nil || used {
		t.Fatalf("older helper: used = %t, err = %v", used, err)
	}
}

func TestScratchpadUninspectableHelper(t *testing.T) {
	ready := os.Getenv("PLATFORM_SCRATCHPAD_HELPER_READY")
	if ready == "" {
		return
	}
	_, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, 4, 0, 0, 0, 0, 0) // PR_SET_DUMPABLE
	if errno != 0 {
		t.Fatalf("PR_SET_DUMPABLE: %v", errno)
	}
	if err := os.WriteFile(ready, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatalf("write ready file: %v", err)
	}
	time.Sleep(30 * time.Second)
}

func TestScratchpadParentHelper(t *testing.T) {
	parentReady := os.Getenv("PLATFORM_SCRATCHPAD_PARENT_READY")
	if parentReady == "" {
		return
	}
	trigger := os.Getenv("PLATFORM_SCRATCHPAD_SPAWN_TRIGGER")
	childReady := os.Getenv("PLATFORM_SCRATCHPAD_CHILD_READY")
	exitAfter := os.Getenv("PLATFORM_SCRATCHPAD_EXIT_AFTER_SPAWN") == "1"

	if err := os.WriteFile(parentReady, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatalf("write parent ready file: %v", err)
	}
	if trigger != "" {
		deadline := time.Now().Add(30 * time.Second)
		for {
			if _, err := os.Stat(trigger); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for spawn trigger")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestScratchpadUninspectableHelper$")
	cmd.Dir = "/"
	cmd.Env = append(os.Environ(),
		"PLATFORM_SCRATCHPAD_PARENT_READY=",
		"PLATFORM_SCRATCHPAD_HELPER_READY="+childReady,
	)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child helper: %v", err)
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		if _, err := os.Stat(childReady); err == nil {
			break
		}
		if time.Now().After(deadline) {
			_ = cmd.Process.Kill()
			t.Fatal("child helper did not become ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if exitAfter {
		return
	}
	time.Sleep(30 * time.Second)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
}

func TestScratchpadPrivateCleanerHelper(t *testing.T) {
	tempRoot := os.Getenv("PLATFORM_SCRATCHPAD_CLEANER_TEMPROOT")
	if tempRoot == "" {
		return
	}
	repo := os.Getenv("PLATFORM_SCRATCHPAD_CLEANER_REPO")
	firstRunUnixNano, err := strconv.ParseInt(os.Getenv("PLATFORM_SCRATCHPAD_CLEANER_FIRST_RUN"), 10, 64)
	if err != nil {
		t.Fatalf("parse firstRunAt: %v", err)
	}
	firstRunAt := time.Unix(0, firstRunUnixNano)

	_, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, 4, 0, 0, 0, 0, 0) // PR_SET_DUMPABLE
	if errno != 0 {
		t.Fatalf("PR_SET_DUMPABLE: %v", errno)
	}
	selfProc := fmt.Sprintf("/proc/%d", os.Getpid())
	if _, err := os.ReadFile(filepath.Join(selfProc, "environ")); !os.IsPermission(err) {
		t.Fatalf("self environ error = %v, want permission denied", err)
	}
	rawStat, err := os.ReadFile(filepath.Join(selfProc, "stat"))
	if err != nil {
		t.Fatalf("read self stat: %v", err)
	}
	selfStat, err := parseProcessStat(rawStat)
	if err != nil {
		t.Fatalf("parse self stat: %v", err)
	}
	if processStartedBefore("/proc", selfStat.startTicks, firstRunAt) {
		t.Fatal("restarted cleaner unexpectedly predated FirstRunAt")
	}

	c := DefaultCleaner()
	c.TempRoot = tempRoot
	result, err := c.Clean(context.Background(), Request{
		Workdir:    repo,
		RepoPath:   repo,
		SessionID:  testSession,
		FirstRunAt: firstRunAt,
	})
	if err != nil || result.Status != StatusCleaned {
		t.Fatalf("Clean result = %+v, err = %v; want StatusCleaned", result, err)
	}
}

func waitForPIDFile(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(testWaitBound(t))
	for {
		if data, err := os.ReadFile(path); err == nil && len(data) > 0 {
			pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
			if err == nil && pid > 0 {
				return pid
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for pid file %s", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func killPIDOnCleanup(t *testing.T, pid int) {
	t.Helper()
	t.Cleanup(func() {
		if proc, err := os.FindProcess(pid); err == nil {
			_ = proc.Kill()
		}
	})
}

func TestCleanSkipsRestartedServerProcess(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read a non-dumpable server's environ")
	}

	t.Run("fake_proc", func(t *testing.T) {
		c, repo, dir := testCleaner(t)
		c.SelfPID = 500
		proc := fakeProcess(t, c.ProcRoot, 500, 'S', "delta-agent\x00serve\x00")
		if err := os.Chmod(filepath.Join(proc, "environ"), 0); err != nil {
			t.Fatal(err)
		}
		makeScratchpad(t, dir)
		result, err := c.Clean(context.Background(), Request{
			Workdir: repo, RepoPath: repo, SessionID: testSession, FirstRunAt: time.Now().Add(-2 * time.Hour),
		})
		if err != nil || result.Status != StatusCleaned {
			t.Fatalf("result = %+v, err = %v; want StatusCleaned", result, err)
		}
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("scratchpad still exists: %v", err)
		}
	})

	t.Run("real_private_memory_server", func(t *testing.T) {
		// Let any pre-existing non-dumpable processes on the host predate
		// firstRunAt while the newly spawned cleaner process starts after it.
		time.Sleep(1500 * time.Millisecond)
		firstRunAt := time.Now()

		tempRoot := t.TempDir()
		repo := t.TempDir()
		c := DefaultCleaner()
		c.TempRoot = tempRoot
		dir, err := c.Directory(repo, testSession)
		if err != nil {
			t.Fatal(err)
		}
		makeScratchpad(t, dir)

		cmd := exec.Command(os.Args[0], "-test.run=^TestScratchpadPrivateCleanerHelper$")
		cmd.Dir = "/"
		cmd.Env = append(os.Environ(),
			"PLATFORM_SCRATCHPAD_CLEANER_TEMPROOT="+tempRoot,
			"PLATFORM_SCRATCHPAD_CLEANER_REPO="+repo,
			"PLATFORM_SCRATCHPAD_CLEANER_FIRST_RUN="+strconv.FormatInt(firstRunAt.UnixNano(), 10),
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("private-memory cleaner failed: %v\n%s", err, out)
		}
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("scratchpad still exists: %v", err)
		}
	})
}

func TestCleanIgnoresUnrelatedUnreadableProcess(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read non-dumpable processes and mode-000 proc fixtures")
	}

	t.Run("fake_existing_shell_and_new_pty_tab", func(t *testing.T) {
		boot := int64(1000)
		sessionStartedAt := time.Unix(1050, 0)

		// Case 1: unreadable btop started at tick 8000 inside an existing shell
		// (pid 200, tick 100 < sessionStartedAt) sharing session 200.
		c, repo, dir := testCleaner(t)
		fakeProcessWithSpec(t, c.ProcRoot, boot, fakeProcSpec{
			pid: 200, comm: "zsh", ppid: 100, sid: 200, tty: 34816, startTicks: 100,
			cmdline: "-zsh\x00",
		})
		btop := fakeProcessWithSpec(t, c.ProcRoot, boot, fakeProcSpec{
			pid: 300, comm: "btop", ppid: 200, sid: 200, tty: 34816, startTicks: 8000,
			cmdline: "btop\x00",
		})
		if err := os.Chmod(filepath.Join(btop, "environ"), 0); err != nil {
			t.Fatal(err)
		}
		makeScratchpad(t, dir)
		result, err := c.Clean(context.Background(), Request{
			Workdir: repo, RepoPath: repo, SessionID: testSession, FirstRunAt: sessionStartedAt,
		})
		if err != nil || result.Status != StatusCleaned {
			t.Fatalf("existing shell: result = %+v, err = %v; want StatusCleaned", result, err)
		}

		// Case 2: new terminal tab zsh (pid 400, tick 7000 >= sessionStartedAt,
		// setsid with tty != 0) opened in an existing terminal emulator kitty
		// (pid 150, tick 100 < sessionStartedAt), running unreadable btop.
		c2, repo2, dir2 := testCleaner(t)
		fakeProcessWithSpec(t, c2.ProcRoot, boot, fakeProcSpec{
			pid: 150, comm: "kitty", ppid: 10, sid: 150, tty: 0, startTicks: 100,
			cmdline: "kitty\x00",
		})
		fakeProcessWithSpec(t, c2.ProcRoot, boot, fakeProcSpec{
			pid: 400, comm: "zsh", ppid: 150, sid: 400, tty: 34817, startTicks: 7000,
			cmdline: "/bin/zsh\x00",
		})
		btop2 := fakeProcessWithSpec(t, c2.ProcRoot, boot, fakeProcSpec{
			pid: 401, comm: "btop", ppid: 400, sid: 400, tty: 34817, startTicks: 8000,
			cmdline: "btop\x00",
		})
		if err := os.Chmod(filepath.Join(btop2, "environ"), 0); err != nil {
			t.Fatal(err)
		}
		makeScratchpad(t, dir2)
		result, err = c2.Clean(context.Background(), Request{
			Workdir: repo2, RepoPath: repo2, SessionID: testSession, FirstRunAt: sessionStartedAt,
		})
		if err != nil || result.Status != StatusCleaned {
			t.Fatalf("new terminal tab: result = %+v, err = %v; want StatusCleaned", result, err)
		}
	})

	t.Run("real_unrelated_process", func(t *testing.T) {
		stateDir := t.TempDir()
		parentReady := filepath.Join(stateDir, "parent-ready")
		trigger := filepath.Join(stateDir, "spawn")
		childReady := filepath.Join(stateDir, "child-ready")

		parentCmd := exec.Command(os.Args[0], "-test.run=^TestScratchpadParentHelper$")
		parentCmd.Dir = "/"
		parentCmd.Env = append(os.Environ(),
			"PLATFORM_SCRATCHPAD_PARENT_READY="+parentReady,
			"PLATFORM_SCRATCHPAD_SPAWN_TRIGGER="+trigger,
			"PLATFORM_SCRATCHPAD_CHILD_READY="+childReady,
		)
		parentCmd.Stderr = os.Stderr
		if err := parentCmd.Start(); err != nil {
			t.Skipf("start parent helper: %v", err)
		}
		t.Cleanup(func() {
			_ = parentCmd.Process.Kill()
			_ = parentCmd.Wait()
		})
		_ = waitForPIDFile(t, parentReady)

		// Ensure the unrelated parent clearly predates the Claude session start,
		// then spawn the non-dumpable child after the session began.
		time.Sleep(1500 * time.Millisecond)
		firstRunAt := time.Now()
		if err := os.WriteFile(trigger, []byte("go"), 0o600); err != nil {
			t.Fatal(err)
		}
		childPID := waitForPIDFile(t, childReady)
		killPIDOnCleanup(t, childPID)

		childProc := fmt.Sprintf("/proc/%d", childPID)
		if _, err := os.ReadFile(filepath.Join(childProc, "environ")); !os.IsPermission(err) {
			t.Fatalf("child environ error = %v, want permission denied", err)
		}

		tempRoot := t.TempDir()
		repo := t.TempDir()
		c := DefaultCleaner()
		c.TempRoot = tempRoot
		dir, err := c.Directory(repo, testSession)
		if err != nil {
			t.Fatal(err)
		}
		makeScratchpad(t, dir)

		result, err := c.Clean(context.Background(), Request{
			Workdir: repo, RepoPath: repo, SessionID: testSession, FirstRunAt: firstRunAt,
		})
		if err != nil || result.Status != StatusCleaned {
			t.Fatalf("result = %+v, err = %v; want StatusCleaned", result, err)
		}
		if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("scratchpad still exists: %v", err)
		}
	})
}

// TestCleanSkipsProcessThatExitsDuringInspection takes its errors from the
// kernel: a /proc file opened while its process lived answers ESRCH, not
// ENOENT, once that process is reaped.
func TestCleanSkipsProcessThatExitsDuringInspection(t *testing.T) {
	for _, name := range []string{"cmdline", "stat", "environ", "maps"} {
		t.Run(name, func(t *testing.T) {
			child := exec.Command("sleep", "60")
			if err := child.Start(); err != nil {
				t.Skipf("start child: %v", err)
			}
			held, err := os.Open(fmt.Sprintf("/proc/%d/%s", child.Process.Pid, name))
			_ = child.Process.Kill()
			_ = child.Wait()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = held.Close() }()

			c, repo, dir := testCleaner(t)
			gone := filepath.Join(fakeProcess(t, c.ProcRoot, 500, 'S', "worker\x00"), name)
			if err := os.Remove(gone); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(fmt.Sprintf("/proc/self/fd/%d", held.Fd()), gone); err != nil {
				t.Fatal(err)
			}
			if _, err := os.ReadFile(gone); !errors.Is(err, syscall.ESRCH) {
				t.Fatalf("read %s of an exited process: err = %v, want ESRCH", name, err)
			}
			makeScratchpad(t, dir)

			result, err := c.Clean(context.Background(), Request{
				Workdir: repo, RepoPath: repo, SessionID: testSession,
			})
			if err != nil || result.Status != StatusCleaned {
				t.Fatalf("result = %+v, err = %v; want StatusCleaned", result, err)
			}
		})
	}
}

func TestCleanKeepsScratchpadForSessionUnreadableProcess(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read non-dumpable processes and mode-000 proc fixtures")
	}

	t.Run("real_live_session_parent", func(t *testing.T) {
		firstRunAt := time.Now()
		stateDir := t.TempDir()
		parentReady := filepath.Join(stateDir, "parent-ready")
		childReady := filepath.Join(stateDir, "child-ready")

		parentCmd := exec.Command(os.Args[0], "-test.run=^TestScratchpadParentHelper$")
		parentCmd.Dir = "/"
		parentCmd.Env = append(os.Environ(),
			"CLAUDE_CODE_SESSION_ID="+testSession,
			"PLATFORM_SCRATCHPAD_PARENT_READY="+parentReady,
			"PLATFORM_SCRATCHPAD_CHILD_READY="+childReady,
		)
		parentCmd.Stderr = os.Stderr
		if err := parentCmd.Start(); err != nil {
			t.Skipf("start session parent helper: %v", err)
		}
		t.Cleanup(func() {
			_ = parentCmd.Process.Kill()
			_ = parentCmd.Wait()
		})
		_ = waitForPIDFile(t, parentReady)
		childPID := waitForPIDFile(t, childReady)
		killPIDOnCleanup(t, childPID)

		tempRoot := t.TempDir()
		repo := t.TempDir()
		c := DefaultCleaner()
		c.TempRoot = tempRoot
		dir, err := c.Directory(repo, testSession)
		if err != nil {
			t.Fatal(err)
		}
		makeScratchpad(t, dir)

		childProc := fmt.Sprintf("/proc/%d", childPID)
		if used, err := processUsesSince(context.Background(), childProc, dir, testSession, firstRunAt); err == nil || used {
			t.Fatalf("processUsesSince(session child) = (%t, %v), want fail-closed error", used, err)
		}

		result, err := c.Clean(context.Background(), Request{
			Workdir: repo, RepoPath: repo, SessionID: testSession, FirstRunAt: firstRunAt,
		})
		if err != nil || result.Status == StatusCleaned {
			t.Fatalf("result = %+v, err = %v; want scratchpad kept", result, err)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("scratchpad was removed while session child ran: %v", err)
		}
	})

	t.Run("real_orphaned_session_child", func(t *testing.T) {
		// Let pre-existing processes predate firstRunAt, then spawn a session
		// parent that launches a non-dumpable child and immediately exits so the
		// child loses its original parent (reparented to init or systemd --user).
		time.Sleep(1500 * time.Millisecond)
		firstRunAt := time.Now()

		stateDir := t.TempDir()
		parentReady := filepath.Join(stateDir, "parent-ready")
		childReady := filepath.Join(stateDir, "child-ready")

		parentCmd := exec.Command(os.Args[0], "-test.run=^TestScratchpadParentHelper$")
		parentCmd.Dir = "/"
		parentCmd.Env = append(os.Environ(),
			"CLAUDE_CODE_SESSION_ID="+testSession,
			"PLATFORM_SCRATCHPAD_PARENT_READY="+parentReady,
			"PLATFORM_SCRATCHPAD_CHILD_READY="+childReady,
			"PLATFORM_SCRATCHPAD_EXIT_AFTER_SPAWN=1",
		)
		parentCmd.Stderr = os.Stderr
		if err := parentCmd.Start(); err != nil {
			t.Skipf("start session parent helper: %v", err)
		}
		parentPID := waitForPIDFile(t, parentReady)
		childPID := waitForPIDFile(t, childReady)
		killPIDOnCleanup(t, childPID)
		if err := parentCmd.Wait(); err != nil {
			t.Fatalf("session parent exit: %v", err)
		}

		childProc := fmt.Sprintf("/proc/%d", childPID)
		rawStat, err := os.ReadFile(filepath.Join(childProc, "stat"))
		if err != nil {
			t.Fatalf("read orphaned child stat: %v", err)
		}
		childStat, err := parseProcessStat(rawStat)
		if err != nil {
			t.Fatalf("parse orphaned child stat: %v", err)
		}
		if childStat.ppid == parentPID {
			t.Fatalf("orphaned child still has exited parent %d", parentPID)
		}

		tempRoot := t.TempDir()
		repo := t.TempDir()
		c := DefaultCleaner()
		c.TempRoot = tempRoot
		dir, err := c.Directory(repo, testSession)
		if err != nil {
			t.Fatal(err)
		}
		makeScratchpad(t, dir)

		result, err := c.Clean(context.Background(), Request{
			Workdir: repo, RepoPath: repo, SessionID: testSession, FirstRunAt: firstRunAt,
		})
		if err != nil || result.Status != StatusError || !errors.Is(result.Err, fs.ErrPermission) {
			t.Fatalf("result = %+v, err = %v; want fail-closed permission error", result, err)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("scratchpad was removed while orphaned session child ran: %v", err)
		}
	})

	t.Run("fake_reparenting_and_runtime_boundaries", func(t *testing.T) {
		boot := int64(1000)
		sessionStartedAt := time.Unix(1050, 0)

		cases := []struct {
			name  string
			setup func(t *testing.T, root string)
		}{
			{
				name: "reparented_to_systemd_user",
				setup: func(t *testing.T, root string) {
					fakeProcessWithSpec(t, root, boot, fakeProcSpec{
						pid: 10, comm: "systemd", ppid: 1, sid: 10, startTicks: 100,
						cmdline: "/usr/lib/systemd/systemd\x00--user\x00",
					})
					child := fakeProcessWithSpec(t, root, boot, fakeProcSpec{
						pid: 500, comm: "helper", ppid: 10, sid: 10, startTicks: 8000,
					})
					if err := os.Chmod(filepath.Join(child, "environ"), 0); err != nil {
						t.Fatal(err)
					}
				},
			},
			{
				name: "reparented_across_session_to_subreaper",
				setup: func(t *testing.T, root string) {
					fakeProcessWithSpec(t, root, boot, fakeProcSpec{
						pid: 20, comm: "supervisor", ppid: 1, sid: 20, startTicks: 100,
						cmdline: "supervisor\x00",
					})
					child := fakeProcessWithSpec(t, root, boot, fakeProcSpec{
						pid: 501, comm: "helper", ppid: 20, sid: 450, startTicks: 8000,
					})
					if err := os.Chmod(filepath.Join(child, "environ"), 0); err != nil {
						t.Fatal(err)
					}
				},
			},
			{
				name: "setsid_daemon_reparented_to_subreaper",
				setup: func(t *testing.T, root string) {
					fakeProcessWithSpec(t, root, boot, fakeProcSpec{
						pid: 20, comm: "supervisor", ppid: 1, sid: 20, startTicks: 100,
						cmdline: "supervisor\x00",
					})
					child := fakeProcessWithSpec(t, root, boot, fakeProcSpec{
						pid: 502, comm: "helper", ppid: 20, sid: 502, tty: 0, startTicks: 8000,
					})
					if err := os.Chmod(filepath.Join(child, "environ"), 0); err != nil {
						t.Fatal(err)
					}
				},
			},
			{
				name: "reparented_to_namespace_init",
				setup: func(t *testing.T, root string) {
					fakeProcessWithSpec(t, root, boot, fakeProcSpec{
						pid: 30, comm: "box", ppid: 1, sid: 30, startTicks: 100,
						cmdline: "box\x00", status: "Name:\tbox\nPid:\t30\nNSpid:\t30\t1\n",
					})
					child := fakeProcessWithSpec(t, root, boot, fakeProcSpec{
						pid: 503, comm: "helper", ppid: 30, sid: 30, startTicks: 8000,
					})
					if err := os.Chmod(filepath.Join(child, "environ"), 0); err != nil {
						t.Fatal(err)
					}
				},
			},
			{
				name: "entered_task_scope_cgroup",
				setup: func(t *testing.T, root string) {
					fakeProcessWithSpec(t, root, boot, fakeProcSpec{
						pid: 40, comm: "shell", ppid: 2, sid: 40, tty: 34816, startTicks: 100,
						cmdline: "zsh\x00", cgroup: "/user.slice/user-1000.slice/app.slice",
					})
					child := fakeProcessWithSpec(t, root, boot, fakeProcSpec{
						pid: 504, comm: "helper", ppid: 40, sid: 40, tty: 34816, startTicks: 8000,
						cgroup: "/user.slice/user-1000.slice/deltaagent.slice/deltaagent-tasks.slice/delta-agent-task-tsk_1-run_1.scope",
					})
					if err := os.Chmod(filepath.Join(child, "environ"), 0); err != nil {
						t.Fatal(err)
					}
				},
			},
			{
				name: "spawned_inside_termhost_pane",
				setup: func(t *testing.T, root string) {
					fakeProcessWithSpec(t, root, boot, fakeProcSpec{
						pid: 50, comm: "delta-agent", ppid: 10, sid: 50, startTicks: 100,
						cmdline: "/usr/bin/delta-agent\x00host\x00",
					})
					fakeProcessWithSpec(t, root, boot, fakeProcSpec{
						pid: 510, comm: "zsh", ppid: 50, sid: 510, tty: 34818, startTicks: 7000,
						cmdline: "/bin/zsh\x00", environ: "DELTA_AGENT_TASK_ID=tsk_1\x00",
					})
					child := fakeProcessWithSpec(t, root, boot, fakeProcSpec{
						pid: 511, comm: "helper", ppid: 510, sid: 510, tty: 34818, startTicks: 8000,
					})
					if err := os.Chmod(filepath.Join(child, "environ"), 0); err != nil {
						t.Fatal(err)
					}
				},
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				c, repo, dir := testCleaner(t)
				tc.setup(t, c.ProcRoot)
				makeScratchpad(t, dir)
				result, err := c.Clean(context.Background(), Request{
					Workdir: repo, RepoPath: repo, SessionID: testSession, FirstRunAt: sessionStartedAt,
				})
				if err != nil || result.Status != StatusError || !errors.Is(result.Err, fs.ErrPermission) {
					t.Fatalf("result = %+v, err = %v; want fail-closed permission error", result, err)
				}
				if _, err := os.Stat(dir); err != nil {
					t.Fatalf("scratchpad was removed in %s: %v", tc.name, err)
				}
			})
		}
	})
}

func TestProcessUsesRealHelperWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command("sleep", "30")
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		t.Skipf("start helper: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	used, err := processUses(context.Background(), fmt.Sprintf("/proc/%d", cmd.Process.Pid), dir, testSession)
	if err != nil || !used {
		t.Fatalf("used = %t, err = %v", used, err)
	}
}

func TestCleanPermissionRefusalUsesSessionStartThreshold(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can read mode-000 proc fixtures")
	}
	c, repo, dir := testCleaner(t)
	procRoot := t.TempDir()
	c.ProcRoot = procRoot
	proc := fakeProcess(t, procRoot, 129, 'S', "")
	if err := os.Chmod(filepath.Join(proc, "environ"), 0); err != nil {
		t.Fatal(err)
	}
	makeScratchpad(t, dir)
	result, err := c.Clean(context.Background(), Request{
		Workdir: repo, RepoPath: repo, SessionID: testSession, FirstRunAt: time.Now().Add(-30 * time.Minute),
	})
	if err != nil || result.Status != StatusCleaned {
		t.Fatalf("older process: result = %+v, err = %v", result, err)
	}

	makeScratchpad(t, dir)
	result, err = c.Clean(context.Background(), Request{
		Workdir: repo, RepoPath: repo, SessionID: testSession, FirstRunAt: time.Now().Add(-2 * time.Hour),
	})
	if err != nil || result.Status != StatusError || !errors.Is(result.Err, fs.ErrPermission) {
		t.Fatalf("newer process: result = %+v, err = %v", result, err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("scratchpad was removed after a fail-closed refusal: %v", err)
	}
}

func TestCleanKeepsScratchpadUsedByProcess(t *testing.T) {
	c, repo, dir := testCleaner(t)
	makeScratchpad(t, dir)
	fakeProcess(t, c.ProcRoot, 127, 'S', "claude\x00--session-id\x00"+testSession+"\x00")
	result, err := c.Clean(context.Background(), Request{Workdir: repo, RepoPath: repo, SessionID: testSession})
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != StatusInUse || len(result.Processes) != 1 || result.Processes[0] != 127 {
		t.Fatalf("result = %+v", result)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("stat scratchpad: %v", err)
	}
}

func TestPathWithin(t *testing.T) {
	dir := "/tmp/claude-1000/project/session"
	for _, tc := range []struct {
		path string
		want bool
	}{
		{dir, true},
		{dir + "/scratchpad/render.mov", true},
		{dir + "/scratchpad/render.mov (deleted)", true},
		{dir + "-other/file", false},
		{"/tmp/claude-1000/project", false},
		{dir + "/../session/file", true},
	} {
		if got := pathWithin(tc.path, dir); got != tc.want {
			t.Errorf("pathWithin(%q) = %t, want %t", tc.path, got, tc.want)
		}
	}
}
