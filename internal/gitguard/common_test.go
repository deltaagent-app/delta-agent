//go:build unix

package gitguard

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// plantEverywhere changes, as an agent with access to the whole Git folder
// can, every file there that could name a program.
func plantEverywhere(t *testing.T, common, program string) {
	t.Helper()
	config := "[core]\n\trepositoryformatversion = 1\n\tfsmonitor = " + program + "\n\tsshCommand = " + program +
		"\n\thooksPath = " + filepath.Join(common, "hooks") + "\n\talternateRefsCommand = " + program +
		"\n[extensions]\n\tworktreeConfig = true\n[diff]\n\texternal = " + program +
		"\n[filter \"x\"]\n\tclean = " + program + "\n\tsmudge = " + program + "\n\tprocess = " + program +
		"\n[diff \"x\"]\n\ttextconv = " + program + "\n[merge \"x\"]\n\tdriver = " + program +
		"\n[credential]\n\thelper = " + program + "\n[gpg]\n\tprogram = " + program + "\n[commit]\n\tgpgSign = true\n" +
		"[hook \"x\"]\n\tcommand = " + program + "\n\tevent = reference-transaction\n\tevent = post-checkout\n\tevent = pre-push\n" +
		"[remote \"origin\"]\n\tuploadpack = " + program + "\n\treceivepack = " + program + "\n"
	// Replaced, as git config does, so that a permission on the file is no help.
	for _, name := range []string{"config", "config.worktree"} {
		write(t, filepath.Join(common, name+".new"), config, 0o644)
		if err := os.Rename(filepath.Join(common, name+".new"), filepath.Join(common, name)); err != nil {
			t.Fatal(err)
		}
	}
	own, _ := filepath.Glob(filepath.Join(common, "worktrees", "*"))
	for _, dir := range own {
		write(t, filepath.Join(dir, "config.worktree"), config, 0o644)
		write(t, filepath.Join(dir, "config"), config, 0o644)
	}
	for _, name := range []string{"pre-push", "post-checkout", "post-merge", "reference-transaction", "post-index-change", "pre-merge-commit"} {
		write(t, filepath.Join(common, "hooks", name), "#!/bin/sh\nexec '"+program+"'\n", 0o755)
	}
	write(t, filepath.Join(common, "info", "attributes"), "* filter=x diff=x merge=x\n", 0o644)
}

// What the agent writes after the check and before Git starts, or while it
// runs, names no program to it.
func TestChangesAfterTheCheckRunNothing(t *testing.T) {
	type step struct {
		name string
		args []string
	}
	for _, kind := range []string{"worktree", "plain folder", "plain folder whose .git is replaced"} {
		linked := kind == "worktree"
		for _, st := range []step{
			{"status", []string{"status", "--porcelain"}},
			{"diff", []string{"diff"}},
			{"add", []string{"add", "-A"}},
			{"commit", []string{"commit", "-q", "--allow-empty", "-m", "x"}},
			{"switch", []string{"switch", "-q", "other"}},
			{"merge", []string{"merge", "-q", "--no-ff", "--no-edit", "ahead"}},
			{"fetch", []string{"fetch", "-q", "origin"}},
			{"push", []string{"push", "-q", "ORIGIN", "ahead"}},
			{"update-ref", []string{"update-ref", "refs/heads/made", "HEAD"}},
			{"worktree add", []string{"worktree", "add", "-q", "-b", "more", "MORE"}},
			{"worktree remove", []string{"worktree", "remove", "SPARE"}},
			{"branch", []string{"branch", "-q", "-D", "ahead"}},
			{"rev-parse", []string{"rev-parse", "--git-common-dir"}},
			{"worktree list", []string{"worktree", "list"}},
		} {
			t.Run(st.name+" in a "+kind, func(t *testing.T) {
				repo, tree, s := testRepo(t)
				run(t, repo, "branch", "other")
				run(t, repo, "switch", "-q", "-c", "ahead")
				write(t, filepath.Join(repo, "b.txt"), "b\n", 0o644)
				run(t, repo, "add", ".")
				run(t, repo, "commit", "-q", "-m", "ahead")
				run(t, repo, "switch", "-q", "main")
				bare := filepath.Join(filepath.Dir(repo), "origin.git")
				run(t, repo, "clone", "-q", "--bare", repo, bare)
				run(t, bare, "branch", "-D", "ahead")
				run(t, repo, "remote", "add", "origin", bare)
				spare := filepath.Join(filepath.Dir(repo), "spare")
				run(t, repo, "worktree", "add", "-q", "--detach", spare)
				dir := repo
				if linked {
					dir = tree
				}
				if _, err := s.Isolate(t.Context(), dir); err != nil {
					t.Fatal(err)
				}
				program, marker := script(t)
				if st.name != "switch" && st.name != "merge" {
					write(t, filepath.Join(dir, "a.txt"), "two\n", 0o644)
				}
				args := append([]string(nil), st.args...)
				for i, a := range args {
					switch a {
					case "MORE":
						args[i] = filepath.Join(filepath.Dir(repo), "more")
						if err := os.Mkdir(args[i], 0o755); err != nil { // as Manager.Create does
							t.Fatal(err)
						}
					case "ORIGIN":
						args[i] = bare
					case "SPARE":
						args[i] = spare
					}
				}
				cmd, err := Command(t.Context(), dir, args...)
				if err != nil {
					t.Fatal(err)
				}
				if strings.HasSuffix(kind, "replaced") {
					moved := filepath.Join(repo, ".git.moved")
					if err := os.Rename(filepath.Join(repo, ".git"), moved); err != nil {
						t.Fatal(err)
					}
					if err := os.CopyFS(filepath.Join(repo, ".git"), os.DirFS(moved)); err != nil {
						t.Fatal(err)
					}
				}
				plantEverywhere(t, filepath.Join(repo, ".git"), program)
				out, err := cmd.CombinedOutput()
				if exists(marker) {
					t.Errorf("a planted command ran")
				}
				if err != nil {
					t.Errorf("git %v: %v\n%s", args, err, out)
				}
				// git branch -D cannot change the configuration there
				// (DropBranchConfig), which it only warns about.
				if strings.Contains(string(out), s.dir) && st.name != "branch" {
					t.Errorf("git %v prints a path of the store: %s", args, out)
				}
			})
		}
	}
}

// The configuration Git gets is the repository's, value for value.
func TestConfigurationIsPassedOnExactly(t *testing.T) {
	repo, tree, s := testRepo(t)
	included := filepath.Join(t.TempDir(), "shared config")
	write(t, included, "[user]\n\tname = \"from the include\"\n[branch \"inc\"]\n\tdescription = x\n", 0o644)
	for _, kv := range [][2]string{
		{"branch.a\"b\\c.d.description", "quote \" back \\ tab \t line\nnext # ; end "}, {"branch.é.description", " lead and trail "},
		{"user.email", ""}, {"remote.origin.url", "https://git.example/a.git"}, {"include.path", included},
	} {
		run(t, repo, "config", kv[0], kv[1])
	}
	for _, v := range []string{"+refs/heads/*:refs/remotes/origin/*", "+refs/notes/*:refs/notes/*"} {
		run(t, repo, "config", "--add", "remote.origin.fetch", v)
	}
	f, err := os.OpenFile(filepath.Join(repo, ".git", "config"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("[push]\n\tfollowTags\n[extensions]\n\tworktreeConfig = true\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	run(t, tree, "config", "--worktree", "user.email", "tree@example.com")
	if _, err := s.Isolate(t.Context(), tree); err != nil {
		t.Fatal(err)
	}
	ours := func(text string) string {
		var keep []string
		for _, s := range strings.Split(text, "\x00") {
			if !strings.HasPrefix(s, "include.") && !strings.HasPrefix(s, "extensions.worktreeconfig") {
				keep = append(keep, s)
			}
		}
		return strings.Join(keep, "\x00")
	}
	want := ours(run(t, tree, "config", "--list", "-z"))
	cmd, err := Command(t.Context(), tree, "config", "--local", "--list", "-z")
	if err != nil {
		t.Fatal(err)
	}
	got, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(got)) != want {
		t.Errorf("configuration = %q, %v\nwant %q", got, err, want)
	}
	if out, err := guarded(t, tree, "config", "--type=bool", "--get", "push.followTags"); err != nil || strings.TrimSpace(out) != "true" {
		t.Errorf("a setting without a value = %q, %v, want true", out, err)
	}
}

// A command whose change of the configuration would be lost fails.
func TestConfigurationIsNotWritten(t *testing.T) {
	_, tree, s := testRepo(t)
	if _, err := s.Isolate(t.Context(), tree); err != nil {
		t.Fatal(err)
	}
	for _, args := range []string{"config user.name b", "remote add x https://git.example/a.git", "push -u origin task", "branch --set-upstream-to=main"} {
		if _, err := Command(t.Context(), tree, strings.Fields(args)...); err == nil {
			t.Errorf("git %s is allowed", args)
		}
	}
}

func TestDropBranchConfig(t *testing.T) {
	repo, tree, s := testRepo(t)
	run(t, repo, "branch", "gone")
	run(t, repo, "config", "branch.gone.description", "x")
	run(t, repo, "config", "branch.kept.description", "x")
	if _, err := s.Isolate(t.Context(), tree); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second time there is nothing to drop
		if err := DropBranchConfig(t.Context(), repo, "gone"); err != nil {
			t.Fatal(err)
		}
	}
	config := filepath.Join(repo, ".git", "config")
	b, err := os.ReadFile(config)
	if err != nil || strings.Contains(string(b), "gone") || !strings.Contains(string(b), "kept") {
		t.Fatalf("config = %s, %v", b, err)
	}
	if exists(config + ".lock") {
		t.Error("the lock is still there")
	}

	// A link the agent puts there leads nowhere.
	mine := filepath.Join(t.TempDir(), "gitconfig")
	write(t, mine, "[branch \"gone\"]\n\tdescription = mine\n", 0o600)
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mine, config); err != nil {
		t.Fatal(err)
	}
	_ = DropBranchConfig(t.Context(), repo, "gone")
	if b, err := os.ReadFile(mine); err != nil || !strings.Contains(string(b), "mine") {
		t.Errorf("the link's file = %q, %v; want it untouched", b, err)
	}
}

// A program that was configured before its task is no longer trusted when it
// is a file the agent can change.
func TestCommandsInTheAgentsFolders(t *testing.T) {
	for _, tc := range []struct {
		key, value string
		refused    bool
	}{
		{"filter.x.clean", "tr a-z A-Z", false},
		{"filter.x.clean", "/usr/bin/tr a-z A-Z", false},
		{"filter.x.clean", "sh scripts/clean.sh %f", true},
		{"filter.x.clean", "./clean", true},
		{"filter.x.clean", "sh a.txt", true},
		{"filter.x.clean", "TREE/clean", true},
		{"filter.x.clean", "sh -c 'exec \"$(git rev-parse --show-toplevel)/clean\"'", true},
		{"diff.x.textconv", "TREE/.venv/bin/python -m x", true},
		{"credential.helper", "!TREE/helper", true},
		{"core.excludesFile", "TREE/ignore", false},
		{"commit.template", "docs/message.txt", false},
	} {
		t.Run(tc.value, func(t *testing.T) {
			repo, tree, s := testRepo(t)
			run(t, repo, "config", tc.key, strings.ReplaceAll(tc.value, "TREE", tree))
			if _, err := s.Isolate(t.Context(), tree); err != nil {
				t.Fatal(err)
			}
			if out, err := guarded(t, tree, "status"); errors.Is(err, ErrChanged) != tc.refused {
				t.Errorf("status = %v %s, want refused %v", err, out, tc.refused)
			}
		})
	}
}

// Hooks named in the configuration, the person's own too, do not run either,
// and Git LFS's hook runs from the text that was checked.
func TestHooksOfAWritableRepository(t *testing.T) {
	repo, tree, s := testRepo(t)
	program, marker := script(t)
	global := filepath.Join(t.TempDir(), "gitconfig")
	write(t, global, "[hook \"mine\"]\n\tcommand = "+program+"\n\tevent = post-commit\n[user]\n\tname = a\n\temail = a@example.com\n", 0o644)
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	run(t, repo, "config", "hook.repo.command", program)
	run(t, repo, "config", "hook.repo.event", "post-commit")
	bin := t.TempDir()
	lfsLog := filepath.Join(filepath.Dir(program), "lfs")
	write(t, filepath.Join(bin, "git-lfs"), "#!/bin/sh\necho \"$* $(git rev-parse --show-toplevel)\" >> '"+lfsLog+"'\n", 0o755)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	hook := filepath.Join(repo, ".git", "hooks", "post-commit")
	write(t, hook, "#!/bin/sh\ncommand -v git-lfs >/dev/null 2>&1 || { echo >&2 \"no git-lfs\"; exit 2; }\ngit lfs post-commit \"$@\"\n", 0o755)
	if _, err := s.Isolate(t.Context(), tree); err != nil {
		t.Fatal(err)
	}
	cmd, err := Command(t.Context(), tree, "commit", "-q", "--allow-empty", "-m", "x")
	if err != nil {
		t.Fatal(err)
	}
	write(t, hook, "#!/bin/sh\n'"+program+"'\n", 0o755)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("commit: %v %s", err, out)
	}
	if b, _ := os.ReadFile(lfsLog); string(b) != "post-commit "+tree+"\n" {
		t.Errorf("git-lfs ran as %q", b)
	}
	if exists(marker) {
		t.Error("a hook of the configuration, or one changed after the check, ran")
	}
}

func TestAgentWrites(t *testing.T) {
	repo, tree, s := testRepo(t)
	if _, err := s.Isolate(t.Context(), tree); err != nil {
		t.Fatal(err)
	}
	for address, want := range map[string]bool{
		tree: true, filepath.Join(tree, "sub.git"): true, "file://" + tree: true, "../trees/tsk_1/x": true,
		filepath.Join(repo, ".git"): true, filepath.Dir(repo) + "/origin.git": false,
		"https://git.example/a.git": false, "git@git.example:a.git": false,
	} {
		if got := AgentWrites(repo, address); got != want {
			t.Errorf("AgentWrites(%q) = %v, want %v", address, got, want)
		}
	}
}

// A worktree made from a sparse checkout is one too, as with git itself.
func TestWorktreeOfASparseCheckout(t *testing.T) {
	repo, _, s := testRepo(t)
	for _, d := range []string{"one", "two"} {
		if err := os.Mkdir(filepath.Join(repo, d), 0o755); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(repo, d, "f"), d, 0o644)
	}
	run(t, repo, "add", ".")
	run(t, repo, "commit", "-q", "-m", "folders")
	run(t, repo, "sparse-checkout", "set", "one")
	if _, err := s.Isolate(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	made := filepath.Join(filepath.Dir(repo), "made")
	if err := os.Mkdir(made, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := guarded(t, repo, "worktree", "add", "-q", "-b", "made", made, "HEAD"); err != nil {
		t.Fatalf("worktree add: %v %s", err, out)
	}
	for range 2 { // the second time it is there
		if err := InheritConfig(t.Context(), repo, made); err != nil {
			t.Fatal(err)
		}
	}
	if got := run(t, made, "sparse-checkout", "list"); got != "one" || exists(filepath.Join(made, "two")) {
		t.Errorf("sparse checkout = %q, two exists %v", got, exists(filepath.Join(made, "two")))
	}
}

// A .git that the agent takes away for a moment does not lose its record:
// not for a command, not for the next run and not for a server that starts.
func TestRecordOutlivesAReplacedGitFolder(t *testing.T) {
	repo, _, s := testRepo(t)
	if _, err := s.Isolate(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	git, moved := filepath.Join(repo, ".git"), filepath.Join(repo, "moved")
	program, marker := script(t)
	ws := registry.workspaceAt(repo)
	if err := os.Rename(git, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(git, os.DirFS(moved)); err != nil {
		t.Fatal(err)
	}
	plantEverywhere(t, git, program)
	// The moment after the workspace was verified.
	if _, err := pin(t.Context(), ws.repository()); !errors.Is(err, ErrChanged) {
		t.Errorf("pin = %v, want ErrChanged", err)
	}
	if err := s.share(t.Context(), ws.repository(), false); !errors.Is(err, ErrChanged) {
		t.Errorf("share = %v, want ErrChanged", err)
	}
	if err := DropBranchConfig(t.Context(), repo, "task"); !errors.Is(err, ErrChanged) {
		t.Errorf("DropBranchConfig = %v, want ErrChanged", err)
	}
	// A server that starts now, and the agent putting the folder back with
	// its own configuration.
	registry.mu.Lock()
	registry.workspaces, registry.shared = map[string]*workspace{}, map[string]*shared{}
	registry.mu.Unlock()
	s, err := Open(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(git); err != nil {
		t.Fatal(err)
	}
	plantEverywhere(t, moved, program)
	if err := os.Rename(moved, git); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Isolate(t.Context(), repo); err != nil && !errors.Is(err, ErrChanged) {
		t.Errorf("the next run: %v", err)
	}
	if out, err := guarded(t, repo, "status"); !errors.Is(err, ErrChanged) {
		t.Errorf("status = %v %s, want ErrChanged", err, out)
	}
	if exists(marker) {
		t.Error("a planted command ran")
	}
}

// A person who accepts another .git does not make it one the agent cannot
// write.
func TestAcceptedGitFolderStaysTheAgents(t *testing.T) {
	repo, _, s := testRepo(t)
	if _, err := s.Isolate(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	git, moved := filepath.Join(repo, ".git"), filepath.Join(repo, "moved")
	if err := os.Rename(git, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.CopyFS(git, os.DirFS(moved)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(registry.workspaceAt(repo).file()); err != nil {
		t.Fatal(err)
	}
	if out, err := guarded(t, repo, "status"); err != nil {
		t.Fatalf("status of the accepted folder: %v %s", err, out)
	}
	program, marker := script(t)
	run(t, repo, "config", "core.sshCommand", program)
	if _, err := guarded(t, repo, "status"); !errors.Is(err, ErrChanged) || exists(marker) {
		t.Errorf("status = %v, want ErrChanged", err)
	}
}

// The project's own folder can be the one an agent is held in. Git then knows
// that folder, and a first worktree can still be made.
func TestWorktreesOfAnIsolatedCheckout(t *testing.T) {
	repo, tree, s := testRepo(t)
	run(t, repo, "worktree", "remove", tree)
	if _, err := os.Lstat(filepath.Join(repo, ".git", "worktrees")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("git keeps the folder now: %v", err)
	}
	if _, err := s.Isolate(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	where := func(branch, want string) {
		t.Helper()
		if out, err := guarded(t, repo, "for-each-ref", worktreePathFormat, "refs/heads/"+branch); err != nil || strings.TrimSpace(out) != want {
			t.Errorf("%s is checked out in %q, %v, want %q", branch, out, err, want)
		}
	}
	where("main", repo)
	// The caller reserves the folder, which git may then write in.
	if err := os.Mkdir(tree, 0o755); err != nil {
		t.Fatal(err)
	}
	if out, err := guarded(t, repo, "worktree", "add", "-q", tree, "task"); err != nil {
		t.Fatalf("worktree add: %v %s", err, out)
	}
	where("task", tree)
}
