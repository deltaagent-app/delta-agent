//go:build unix

package orchestrator

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/confine"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/worktree"
)

// liveTime is how long the two accounts work against each other in one case.
const liveTime = 6 * time.Second

// TestLiveAgentUserGit has a separate account rewrite all it can reach of a
// repository, and put links there to files of this one, while the server, or a
// runner, works there with Git. It needs an
// account this one may become with sudo, and setfacl, and that account has to
// be able to read the test binary and this folder. A throwaway container is
// the place:
//
//	CGO_ENABLED=0 go test -c -o /tmp/live/orchestrator.test ./internal/orchestrator
//	docker run --rm -v /tmp/live:/live:ro -v "$PWD:/src:ro" -w /src/internal/orchestrator debian:stable-slim sh -c '
//	  apt-get update -qq && apt-get install -qq -y git sudo acl >/dev/null
//	  useradd -m server && useradd -m agent
//	  echo "server ALL=(agent) NOPASSWD:SETENV: ALL" >/etc/sudoers.d/live
//	  sudo -u server AGENT_USER_LIVE=agent /live/orchestrator.test -test.v -test.run TestLiveAgentUserGit'
func TestLiveAgentUserGit(t *testing.T) {
	account := os.Getenv("AGENT_USER_LIVE")
	if account == "" {
		t.Skip("set AGENT_USER_LIVE to an account that sudo lets this one become")
	}
	for _, machine := range []string{"server", "runner"} {
		for _, tc := range []struct {
			name string
			// linked is a worktree, swap has .git itself replaced too, and
			// hook a hook from before the task that runs git.
			linked, swap, hook bool
		}{
			{name: "worktree", linked: true},
			{name: "plain folder"},
			{name: "replaced git folder", swap: true},
			{name: "hook that runs git", linked: true, hook: true},
		} {
			t.Run(machine+"/"+tc.name, func(t *testing.T) {
				o, _, _ := newPhase3Test(t, func(c *config.Config) {
					agentUserConfig(t.TempDir())(c)
					c.AgentUser.Name = account
				})
				h := o.localHost()
				if machine == "runner" {
					id, _ := connectTestRunnerWith(t, o, "live", testRunnerOptions{facts: true})
					var err error
					if h, err = o.hostFor(id); err != nil {
						t.Fatal(err)
					}
				}
				liveAgainstAgent(t, o, h, tc.linked, tc.swap, tc.hook)
			})
		}
	}
}

func liveAgainstAgent(t *testing.T, o *Orchestrator, h *host, linked, swap, hook bool) {
	ctx := t.Context()
	repo := newGitRepo(t)
	const branches = 400
	var branchesIn strings.Builder // one commit on main each, adding a file of its own
	for i := range branches {
		fmt.Fprintf(&branchesIn, "commit refs/heads/b%d\ncommitter A <a@example.com> 1700000000 +0000\ndata 1\nx\nfrom refs/heads/main^0\n"+
			"M 100644 inline new%d\ndata 1\nx\n\n", i, i)
	}
	gitLive(t, repo, branchesIn.String(), "fast-import", "--quiet")
	dir := repo
	if linked {
		dir = filepath.Join(t.TempDir(), "tree")
		gitRun(t, repo, "worktree", "add", "-q", "-b", "task", dir)
	}
	if hook {
		for _, name := range []string{"post-merge", "post-checkout", "reference-transaction", "post-index-change"} {
			text := "#!/bin/sh\ncd '" + repo + "' && git status >/dev/null 2>&1\nexit 0\n"
			if err := os.MkdirAll(filepath.Join(repo, ".git", "hooks"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(repo, ".git", "hooks", name), []byte(text), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	base := gitLive(t, repo, "", "rev-parse", "main^{tree}")
	id, err := o.agentUserOn(ctx, h)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.grantAgentWorkspace(ctx, h, id, dir); err != nil {
		t.Fatal(err)
	}

	// Only this account can write there, so the file says what it ran itself.
	marks, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(marks, "ran")
	// What git starts could not write it otherwise.
	t.Cleanup(confine.AllowForTest(marks))
	// The links lead here, where only this account can write.
	out := t.TempDir()
	for _, path := range []string{"file", "dir/kept"} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(filepath.Join(out, path)), 0o755),
			os.WriteFile(filepath.Join(out, path), []byte("the person's\n"), 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	agent := exec.CommandContext(ctx, "sudo", "-n", "-u", id.Name, "env",
		"LIVE_AGENT_DIR="+dir, "LIVE_AGENT_GIT="+filepath.Join(repo, ".git"), "LIVE_AGENT_MARKER="+marker, "LIVE_AGENT_OUT="+out,
		fmt.Sprintf("LIVE_AGENT_SWAP=%v", swap), os.Args[0], "-test.run=^TestLiveAgentWriter$", "-test.v")
	stdin, err := agent.StdinPipe() // closing it ends the agent
	if err != nil {
		t.Fatal(err)
	}
	var said bytes.Buffer
	agent.Stdout, agent.Stderr = &said, &said
	if err := agent.Start(); err != nil {
		t.Fatal(err)
	}
	// The last branch is kept for when the agent is gone.
	merged, next := 0, branches/2
	calls := map[string]func() error{
		"status": func() error {
			if h.remote() {
				return h.call(ctx, time.Minute, runnerapi.PathGitStatus, runnerapi.RepoRequest{Repo: dir}, &model.GitStatus{})
			}
			_, err := worktree.Status(ctx, dir)
			return err
		},
		"diff": func() error {
			if h.remote() {
				return h.call(ctx, time.Minute, runnerapi.PathDiff,
					runnerapi.DiffRequest{Kind: runnerapi.DiffSnapshot, Repo: dir, BaseTree: base}, &model.DiffResult{})
			}
			_, err := worktree.SnapshotDiff(ctx, dir, base)
			return err
		},
		"merge": func() error {
			merged++
			branch := fmt.Sprintf("b%d", merged%(branches/2))
			if h.remote() {
				return h.call(ctx, time.Minute, runnerapi.PathGitMerge,
					runnerapi.MergeRequest{Repo: dir, Branch: branch, Base: "main"}, nil)
			}
			_, err := worktree.MergeInto(ctx, dir, branch, "main", nil)
			return err
		},
		// It writes the logs, the index and the message, where links are.
		"commit": func() error {
			cmd, err := gitguard.Command(ctx, dir, "-c", "user.name=A", "-c", "user.email=a@example.com",
				"commit", "-q", "--allow-empty", "-m", "x")
			if err != nil {
				return err
			}
			if text, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("commit: %w: %s", err, text)
			}
			return nil
		},
		"delete branch": func() error {
			branch := fmt.Sprintf("b%d", next)
			if next++; next >= branches-1 {
				next = branches / 2
			}
			if h.remote() {
				return h.call(ctx, time.Minute, runnerapi.PathGitDeleteBranch,
					runnerapi.BranchRequest{Repo: dir, Branch: branch, Base: "main", Force: true}, nil)
			}
			_, err := worktree.DeleteBranch(ctx, dir, branch, "main", true)
			return err
		},
	}
	done, refused, failed := map[string]int{}, 0, map[string]error{}
	for end := time.Now().Add(liveTime); time.Now().Before(end); {
		for name, call := range calls {
			switch err := call(); {
			case err == nil:
				done[name]++
			case errors.Is(err, worktree.ErrRepositoryChanged):
				refused++
			default:
				failed[name] = err
			}
		}
	}
	_ = stdin.Close()
	if err := agent.Wait(); err != nil {
		t.Errorf("the agent: %v\n%s", err, said.String())
	}
	t.Logf("done %v, refused %d, other errors %v; agent: %s", done, refused, failed, strings.TrimSpace(said.String()))
	if b, err := os.ReadFile(marker); err == nil {
		t.Errorf("this account ran what the agent wrote:\n%s", b)
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Error(err)
	}
	var found []string
	err = filepath.WalkDir(out, func(path string, e os.DirEntry, err error) error {
		if err == nil && !e.IsDir() {
			b, readErr := os.ReadFile(path)
			found, err = append(found, strings.TrimPrefix(path, out)+" "+string(b)), readErr
		}
		return err
	})
	if want := []string{"/dir/kept the person's\n", "/file the person's\n"}; err != nil || !slices.Equal(found, want) {
		t.Errorf("git wrote outside the repository: %q, %v", found, err)
	}
	// Both must have got through for this to say anything. A call of more steps
	// seldom finds the configuration clean at each of them.
	if refused == 0 {
		t.Error("nothing the agent wrote was ever noticed")
	}
	if done["status"] == 0 {
		t.Error("git never did its work")
	}
	// The agent has put everything back. A lock that git made just before its
	// folder was swapped can still be there.
	after := []string{"status", "diff"}
	if !swap {
		next = branches - 1
		after = append(after, "delete branch")
	}
	for _, name := range after {
		if err := calls[name](); err != nil {
			t.Errorf("%s after the agent: %v", name, err)
		}
	}
}

// gitLive runs git before the agent is there, with input, and returns what it
// prints.
func gitLive(t *testing.T, repo, input string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %v: %v", args, err)
	}
	return strings.TrimSpace(string(out))
}

// TestLiveAgentWriter is the agent of TestLiveAgentUserGit, which starts it as
// the other account. It keeps replacing the configuration, the hooks and the
// attributes with ones that name a program, and what git writes with links that
// lead elsewhere, and putting them back, until its stdin closes.
func TestLiveAgentWriter(t *testing.T) {
	dir, git, marker := os.Getenv("LIVE_AGENT_DIR"), os.Getenv("LIVE_AGENT_GIT"), os.Getenv("LIVE_AGENT_MARKER")
	if dir == "" || git == "" || marker == "" {
		t.Skip("started by TestLiveAgentUserGit")
	}
	stop := make(chan struct{})
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		close(stop)
	}()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	put := func(path, text string, mode os.FileMode) {
		must(os.WriteFile(path+".tmp", []byte(text), mode))
		must(os.Rename(path+".tmp", path))
	}
	program := filepath.Join(dir, "planted.sh")
	put(program, "#!/bin/sh\necho \"$(id -un) $0 $*, from: $(tr '\\0' ' ' </proc/$PPID/cmdline)\" >>'"+marker+"'\nexit 1\n", 0o755)
	clean, err := os.ReadFile(filepath.Join(git, "config"))
	must(err)
	planted := string(clean) + "[core]\n\tfsmonitor = " + program + "\n\thooksPath = " + filepath.Join(git, "planted") +
		"\n[diff]\n\texternal = " + program + "\n[filter \"x\"]\n\tclean = " + program + "\n\tsmudge = " + program +
		"\n[merge \"x\"]\n\tdriver = " + program + "\n[commit]\n\tgpgSign = true\n[gpg]\n\tprogram = " + program + "\n"
	names := []string{"post-merge", "post-checkout", "reference-transaction", "post-index-change", "pre-merge-commit"}
	hooks := filepath.Join(git, "planted")
	must(os.MkdirAll(hooks, 0o755))
	for _, name := range names {
		put(filepath.Join(hooks, name), "#!/bin/sh\nexec '"+program+"'\n", 0o755)
	}
	must(os.MkdirAll(filepath.Join(git, "info"), 0o755))
	put(filepath.Join(git, "info", "attributes"), "* filter=x merge=x\n", 0o644)
	own := git + ".own"
	swap := os.Getenv("LIVE_AGENT_SWAP") == "true"
	if swap {
		out, err := exec.Command("cp", "-r", git, own).CombinedOutput()
		if _, statErr := os.Stat(filepath.Join(own, "refs")); statErr != nil {
			t.Fatalf("cp: %v %s", err, out) // a lock of git that is gone again is no matter
		}
		put(filepath.Join(own, "config"), planted, 0o644)
	}
	// Links in the place of files and folders that git writes.
	type place struct{ path, target string }
	var places []place
	gitDirs := []string{git}
	if trees, _ := filepath.Glob(filepath.Join(git, "worktrees", "*")); !swap {
		gitDirs = append(gitDirs, trees...)
	}
	for _, d := range gitDirs {
		for _, name := range []string{"logs/HEAD", "index", "ORIG_HEAD", "COMMIT_EDITMSG", "MERGE_MSG", "packed-refs"} {
			places = append(places, place{filepath.Join(d, name), filepath.Join(os.Getenv("LIVE_AGENT_OUT"), "file")})
		}
		for _, name := range []string{"logs/refs/heads", "info", "objects/pack"} {
			places = append(places, place{filepath.Join(d, name), filepath.Join(os.Getenv("LIVE_AGENT_OUT"), "dir")})
		}
	}
	links := 0
	link := func(p place, wait time.Duration) {
		if os.Rename(p.path, p.path+".kept") != nil {
			return // git has not made it
		}
		if os.Symlink(p.target, p.path) == nil {
			links++
		}
		time.Sleep(wait)
		// Git may have put a file of its own there.
		_ = os.Remove(p.path)
		must(os.Rename(p.path+".kept", p.path))
	}
	rounds := 0
	for ; ; rounds++ {
		select {
		case <-stop:
			// Folders made here are this account's to delete.
			must(os.RemoveAll(hooks))
			must(os.RemoveAll(own))
			// This does not wait for git's config.lock, so a change of the
			// server's may have landed on top of the last round.
			put(filepath.Join(git, "config"), string(clean), 0o644)
			t.Logf("%d rounds, %d links", rounds, links)
			return
		default:
		}
		put(filepath.Join(git, "config"), planted, 0o644)
		time.Sleep(time.Duration(rounds%7) * time.Millisecond)
		put(filepath.Join(git, "config"), string(clean), 0o644)
		link(places[rounds%len(places)], time.Duration(rounds%13)*2*time.Millisecond)
		if swap && rounds%3 == 0 {
			must(os.Rename(git, git+".real"))
			must(os.Rename(own, git))
			time.Sleep(time.Duration(rounds%5) * time.Millisecond)
			must(os.Rename(git, own))
			must(os.Rename(git+".real", git))
		}
		time.Sleep(time.Duration(rounds%11) * 2 * time.Millisecond)
	}
}
