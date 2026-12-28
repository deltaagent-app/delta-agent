package orchestrator

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
)

// stubAgentSudo makes the stubbed sudo run its command for real as the
// current user, who stands in for the agent: "-user platform-agent" matches
// the current user, and setfacl is a script that gives the owner rwx on each
// folder, the same-user equivalent of the server's ACL entry. With fail set,
// sudo fails with that message instead.
func stubAgentSudo(t *testing.T, stub *agentUserStub, fail string) (find, setfacl string) {
	t.Helper()
	me, err := user.Current()
	if err != nil {
		t.Skipf("current user: %v", err)
	}
	find, err = exec.LookPath("find")
	if err != nil {
		t.Skip("find is not installed")
	}
	setfacl = filepath.Join(t.TempDir(), "setfacl")
	script := "#!/bin/sh\n# setfacl -m <entry> <folder>...\nshift 2\nexec chmod u+rwx \"$@\"\n"
	if err := os.WriteFile(setfacl, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	prevLook, prevCmd := agentLookPath, agentCommand
	t.Cleanup(func() { agentLookPath, agentCommand = prevLook, prevCmd })
	agentLookPath = func(name string) (string, error) {
		switch name {
		case "find":
			return find, nil
		case "setfacl":
			return setfacl, nil
		}
		return prevLook(name)
	}
	agentCommand = func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name != "/usr/bin/sudo" {
			return prevCmd(ctx, name, args...)
		}
		stub.mu.Lock()
		stub.calls = append(stub.calls, name+" "+strings.Join(args, " "))
		stub.mu.Unlock()
		if fail != "" {
			return []byte(fail), errors.New("exit status 1")
		}
		i := slices.Index(args, "--")
		if i < 0 || i+1 >= len(args) {
			return nil, errors.New("sudo without a command")
		}
		argv := slices.Clone(args[i+1:])
		for j := 1; j < len(argv); j++ {
			if argv[j-1] == "-user" {
				argv[j] = me.Username
			}
		}
		return exec.CommandContext(ctx, argv[0], argv[1:]...).CombinedOutput()
	}
	return find, setfacl
}

// reclaimFixture is a stopped worktree task whose checkout and private git
// directory each hold a folder the server's user cannot empty, as a folder
// the agent user made with mode 0755 is for the server under the ACL mask.
type reclaimFixture struct {
	o      *Orchestrator
	stub   *agentUserStub
	taskID string
	path   string
	gitDir string
}

func newReclaimFixture(t *testing.T, fail string) (*reclaimFixture, string, string) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("chmod-based permission test requires a non-root Unix user")
	}
	stub := stubAgentUser(t, true)
	find, setfacl := stubAgentSudo(t, stub, fail)
	repo := newGitRepo(t)
	dataDir := t.TempDir()
	o, st, _ := newPhase3Test(t, func(c *config.Config) {
		agentUserConfig(dataDir)(c)
		c.Git.Worktrees = true
		c.Git.WorktreeRoot = filepath.Join(t.TempDir(), "worktrees")
	})
	ctx := context.Background()
	const id = "tsk_reclaim"
	path := filepath.Join(t.TempDir(), "wt")
	gitRun(t, repo, "worktree", "add", "-b", "platform/"+id, path)
	// Build output is ignored, so the worktree still counts as clean.
	exclude := filepath.Join(repo, ".git", "info", "exclude")
	if err := os.WriteFile(exclude, []byte("out/\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitDir := filepath.Clean(strings.TrimSpace(gitOutput(t, path, "rev-parse", "--path-format=absolute", "--git-dir")))
	for _, d := range []string{filepath.Join(path, "out", "pkg"), filepath.Join(gitDir, "tool")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "cache"), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(d, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(d, 0o755) })
	}
	now := time.Now().UTC()
	if err := st.CreateTask(ctx, model.Task{
		ID: id, Title: id, Prompt: "build it", RepoPath: repo, AgentKind: "claude",
		Worktree: true, Status: model.TaskStopped, CreatedAt: now, UpdatedAt: now, FinishedAt: &now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateRun(ctx, model.Run{
		ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "test", AgentKind: "claude",
		Status: model.RunEnded, WorktreePath: path, Branch: "platform/" + id,
		StartedAt: now, LastActivityAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	return &reclaimFixture{o: o, stub: stub, taskID: id, path: path, gitDir: gitDir}, find, setfacl
}

func (f *reclaimFixture) grantedToAgent() {
	f.stub.acl[f.path] = "user::rwx\nuser:platform-agent:rwx\nmask::rwx\n"
	f.stub.acl[f.gitDir] = "user::rwx\nuser:platform-agent:rwx\nmask::rwx\n"
}

func (f *reclaimFixture) sudoCalls() []string {
	var calls []string
	for _, c := range f.stub.log() {
		if strings.HasPrefix(c, "/usr/bin/sudo ") {
			calls = append(calls, c)
		}
	}
	return calls
}

// Before the removal, the agent user grants the server's user every folder it
// owns in the worktree and in its private git directory, so a folder the agent
// made with a narrow mode no longer stops the cleanup halfway.
func TestCleanupTaskReclaimsAgentUserFolders(t *testing.T) {
	f, find, setfacl := newReclaimFixture(t, "")
	f.grantedToAgent()

	res, err := f.o.CleanupTask(context.Background(), f.taskID, false)
	if err != nil || res == nil || !res.Removed {
		t.Fatalf("CleanupTask = %+v, %v; want removed", res, err)
	}
	for _, p := range []string{f.path, f.gitDir} {
		if _, err := os.Lstat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s still exists after cleanup (lstat err %v)", p, err)
		}
	}
	calls := f.sudoCalls()
	if len(calls) != 2 {
		t.Fatalf("sudo calls = %q, want one per tree", calls)
	}
	me := strconv.Itoa(os.Getuid())
	for i, tree := range []string{f.path, f.gitDir} {
		want := `/usr/bin/sudo -n -u platform-agent -- /bin/sh -c cd / && exec "$0" "$@" ` + find + " " + tree +
			" -user platform-agent -type d -exec " + setfacl + " -m u:" + me + ":rwx {} +"
		if calls[i] != want {
			t.Errorf("sudo call %d:\n got %s\nwant %s", i, calls[i], want)
		}
	}
}

// A tree whose root has no entry for the agent was never granted to it, so
// nothing runs as the agent. The narrow folder then still stops git, which
// is the failure the reclaim exists for.
func TestCleanupTaskSkipsReclaimOfUngrantedTree(t *testing.T) {
	f, _, _ := newReclaimFixture(t, "")

	_, err := f.o.CleanupTask(context.Background(), f.taskID, false)
	if err == nil || !strings.Contains(err.Error(), "ermission denied") {
		t.Fatalf("CleanupTask = %v, want git's permission error", err)
	}
	if calls := f.sudoCalls(); len(calls) != 0 {
		t.Fatalf("sudo ran for an ungranted tree: %q", calls)
	}
}

// When the reclaim itself fails and the removal then fails too, the error
// names both, so the operator sees why the server lacked access.
func TestCleanupTaskReportsFailedReclaim(t *testing.T) {
	f, _, _ := newReclaimFixture(t, "sudo: a password is required")
	f.grantedToAgent()

	_, err := f.o.CleanupTask(context.Background(), f.taskID, false)
	if err == nil {
		t.Fatal("CleanupTask succeeded with a failed reclaim and a narrow folder")
	}
	for _, want := range []string{"ermission denied", "reclaiming the agent user's folders failed first", "sudo: a password is required"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("CleanupTask error lacks %q:\n%v", want, err)
		}
	}
}
