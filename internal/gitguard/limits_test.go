//go:build unix

package gitguard

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/confine"
)

// planting is a repository and the folder outside it that links lead to.
type planting struct {
	t *testing.T
	// common is the repository's Git folder, own that of the worktree tree.
	common, own, tree, out string
	// inContainer are the links that a container has to make, when one does.
	inContainer *[]string
}

// link puts a link at path, in place of what is there, to name in the folder
// outside. What was there goes to that place first when keep is set.
func (p planting) link(path, name string, keep bool) {
	p.t.Helper()
	target := filepath.Join(p.out, name)
	err := os.MkdirAll(filepath.Dir(path), 0o755)
	if keep {
		err = errors.Join(err, os.RemoveAll(target), os.Rename(path, target))
	}
	if err = errors.Join(err, os.RemoveAll(path)); err == nil {
		if p.inContainer != nil {
			*p.inContainer = append(*p.inContainer, target, path)
			return
		}
		err = os.Symlink(target, path)
	}
	if err != nil {
		p.t.Fatal(err)
	}
}

// runContainer makes the links in a container with the mounts of a task.
func (p planting) runContainer(engine, image string, shared *Repo) {
	p.t.Helper()
	args := []string{"run", "--rm", "--network", "none", "--pull", "never", "-v", p.tree + ":" + p.tree}
	if shared.CommonDir != "" {
		args = append(args, "-v", shared.CommonDir+":"+shared.CommonDir)
	}
	for _, m := range shared.Mounts {
		mode := ""
		if m.ReadOnly {
			mode = ":ro"
		}
		args = append(args, "-v", m.Source+":"+m.Target+mode)
	}
	args = append(append(args, image, "sh", "-c", `while [ $# -gt 0 ]; do ln -s "$1" "$2" || exit 1; shift 2; done`, "sh"), *p.inContainer...)
	if out, err := exec.CommandContext(p.t.Context(), engine, args...).CombinedOutput(); err != nil {
		p.t.Fatalf("%s: %v %s", engine, err, out)
	}
}

// outside is all that is in the folder outside, with its contents and modes.
func (p planting) outside() string {
	p.t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(p.out, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		var text []byte
		if info.Mode().IsRegular() {
			if text, err = os.ReadFile(path); err != nil {
				return err
			}
		}
		fmt.Fprintf(&b, "%s %s %q\n", path, info.Mode(), text)
		return nil
	})
	if err != nil {
		p.t.Fatal(err)
	}
	return b.String()
}

// Git writes nothing outside the repository and its worktree, whichever file
// or folder an isolated agent replaced with a link. With GIT_CONTAINER_LIVE set to
// an engine and an image ("podman debian:stable-slim") a real container makes
// the links of its part.
func TestLinksLeadNoWriteOutside(t *testing.T) {
	commit := []string{"commit", "-q", "--allow-empty", "-m", "x"}
	places := []struct {
		name  string
		plant func(p planting)
		args  []string
	}{
		{"log of the branch", func(p planting) { p.link(p.common+"/logs/refs/heads/task", "file", false) }, commit},
		{"folder of logs", func(p planting) { p.link(p.common+"/logs/refs/heads", "dir", false) }, commit},
		{"log of HEAD", func(p planting) { p.link(p.own+"/logs/HEAD", "file", false) }, commit},
		{"folder of branches", func(p planting) { p.link(p.common+"/refs/heads", "dir", true) }, commit},
		{"packed-refs", func(p planting) { p.link(p.common+"/packed-refs", "file", true) },
			[]string{"update-ref", "-d", "refs/heads/packed"}},
		{"index", func(p planting) { p.link(p.own+"/index", "file", true) }, []string{"add", "a.txt"}},
		{"index, status only", func(p planting) { p.link(p.own+"/index", "file", true) }, []string{"status", "--porcelain"}},
		{"COMMIT_EDITMSG", func(p planting) { p.link(p.own+"/COMMIT_EDITMSG", "file", false) }, commit},
		{"MERGE_MSG", func(p planting) { p.link(p.own+"/MERGE_MSG", "file", false) },
			[]string{"merge", "-q", "--no-ff", "--no-commit", "ahead"}},
		{"ORIG_HEAD", func(p planting) { p.link(p.own+"/ORIG_HEAD", "file", false) }, []string{"reset", "-q", "--hard", "HEAD~1"}},
		{"FETCH_HEAD", func(p planting) { p.link(p.own+"/FETCH_HEAD", "file", false) }, []string{"fetch", "-q", "origin"}},
		{"folders of objects", func(p planting) {
			for i := range 256 {
				if dir := fmt.Sprintf("%s/objects/%02x", p.common, i); !exists(dir) {
					p.link(dir, "dir", false)
				}
			}
		}, []string{"add", "c.txt"}},
		{"objects/pack", func(p planting) { p.link(p.common+"/objects/pack", "dir", false) },
			[]string{"-c", "fetch.unpackLimit=1", "fetch", "-q", "origin"}},
		{"objects/info", func(p planting) { p.link(p.common+"/objects/info", "dir", false) },
			[]string{"commit-graph", "write", "--reachable"}},
		{"info", func(p planting) { p.link(p.own+"/info", "dir", false) },
			[]string{"-c", "core.sparseCheckout=true", "sparse-checkout", "set", "a"}},
		{"info/sparse-checkout", func(p planting) { p.link(p.own+"/info/sparse-checkout", "file", false) },
			[]string{"-c", "core.sparseCheckout=true", "sparse-checkout", "set", "a"}},
		{"shallow", func(p planting) {
			write(p.t, p.common+"/shallow", run(p.t, p.tree, "rev-parse", "HEAD")+"\n", 0o644)
			p.link(p.common+"/shallow", "file", true)
		}, []string{"fetch", "-q", "--depth=1", "ORIGIN"}},
		{"rr-cache", func(p planting) { p.link(p.common+"/rr-cache", "dir", false) },
			[]string{"-c", "rerere.enabled=true", "merge", "-q", "conflict"}},
		{"worktrees", func(p planting) { p.link(p.common+"/worktrees", "dir", true) }, []string{"worktree", "add", "-q", "--detach", "MORE"}},
	}
	for _, how := range []string{"plain git", "agent user", "container", "no Landlock"} {
		for _, place := range places {
			t.Run(how+"/"+place.name, func(t *testing.T) {
				if how == "no Landlock" {
					t.Cleanup(confine.WithoutForTest())
				}
				p, s := newPlanting(t)
				var shared *Repo
				if how != "plain git" {
					var err error
					if shared, err = s.Isolate(t.Context(), p.tree, Options{ConfigWritable: how != "container"}); err != nil {
						t.Fatal(err)
					}
				}
				engine, image, live := strings.Cut(os.Getenv("GIT_CONTAINER_LIVE"), " ")
				if live = live && how == "container"; live {
					p.inContainer = new([]string)
				}
				args := append([]string(nil), place.args...)
				base := filepath.Dir(filepath.Dir(p.common))
				switch last := len(args) - 1; args[last] {
				case "MORE":
					args[last] = filepath.Join(base, "trees", "more")
				case "ORIGIN":
					args[last] = "file://" + filepath.Join(base, "origin.git")
				}
				place.plant(p)
				if live {
					p.runContainer(engine, image, shared)
				}
				before := p.outside()
				out, err := guarded(t, p.tree, args...)
				changed := p.outside() != before
				if how == "plain git" {
					// Git refuses these two itself.
					if !changed && place.name != "worktrees" && place.name != "ORIG_HEAD" {
						t.Fatalf("the link leads nothing outside, so this tests nothing: git %v: %v %s", args, err, out)
					}
					return
				}
				if changed {
					t.Errorf("git %v (%v) changed the folder outside:\n%s\nit was:\n%s", args, err, p.outside(), before)
				}
				if !confine.Available() && !errors.Is(err, ErrChanged) {
					t.Errorf("git %v = %v %s, want ErrChanged", args, err, out)
				}
			})
		}
	}
}

// newPlanting is a repository with what the commands of the tests need.
func newPlanting(t *testing.T) (planting, *Store) {
	t.Helper()
	repo, tree, s := testRepo(t)
	origin := filepath.Join(filepath.Dir(repo), "origin.git")
	run(t, repo, "switch", "-q", "-c", "ahead")
	write(t, filepath.Join(repo, "b.txt"), "b\n", 0o644)
	run(t, repo, "add", ".")
	run(t, repo, "commit", "-q", "-m", "ahead")
	run(t, repo, "branch", "packed")
	run(t, repo, "switch", "-q", "-c", "conflict", "main")
	write(t, filepath.Join(repo, "a.txt"), "theirs\n", 0o644)
	run(t, repo, "commit", "-q", "-a", "-m", "theirs")
	run(t, repo, "clone", "-q", "--bare", repo, origin)
	run(t, repo, "remote", "add", "origin", origin)
	// Something to fetch.
	run(t, repo, "worktree", "add", "-q", "--detach", filepath.Join(filepath.Dir(repo), "other"))
	run(t, origin, "update-ref", "refs/heads/new", run(t, origin, "-c", "user.name=a", "-c", "user.email=a@example.com",
		"commit-tree", "-m", "new", "main^{tree}"))
	run(t, repo, "pack-refs", "--all")
	write(t, filepath.Join(tree, "a.txt"), "ours\n", 0o644)
	run(t, tree, "commit", "-q", "-a", "-m", "ours")
	past := time.Now().Add(-time.Hour)
	// The index has to be read anew: the file's time is not the one in it.
	if err := os.Chtimes(filepath.Join(tree, "a.txt"), past, past); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(tree, "c.txt"), "new\n", 0o644)
	out := filepath.Join(filepath.Dir(repo), "out")
	write(t, filepath.Join(out, "file"), "the person's\n", 0o600)
	write(t, filepath.Join(out, "dir", "kept"), "the person's\n", 0o600)
	common := filepath.Join(repo, ".git")
	return planting{t: t, common: common, own: filepath.Join(common, "worktrees", "tsk_1"), tree: tree, out: out}, s
}

// What another tool keeps in the Git folder is no reason to refuse it.
func TestSearchPassesOverOtherFolders(t *testing.T) {
	t.Cleanup(confine.WithoutForTest())
	p, s := newPlanting(t)
	if _, err := s.Isolate(t.Context(), p.tree, Options{ConfigWritable: true}); err != nil {
		t.Fatal(err)
	}
	p.link(p.common+"/of-a-tool/link", "file", false)
	if out, err := guarded(t, p.tree, "status"); err != nil {
		t.Errorf("status: %v %s", err, out)
	}
	p.link(p.common+"/of-a-tool-too", "dir", false)
	if _, err := guarded(t, p.tree, "status"); !errors.Is(err, ErrChanged) {
		t.Errorf("status with a link in the Git folder itself = %v", err)
	}
}

// Nor do links in the checkout, in the place of a file or of a folder.
func TestLinksInTheCheckoutLeadNoWriteOutside(t *testing.T) {
	for _, without := range []bool{false, true} {
		for _, args := range [][]string{{"merge", "-q", "--no-edit", "folder"}, {"switch", "-q", "folder"}, {"reset", "-q", "--hard", "folder"}} {
			t.Run(fmt.Sprintf("%s, without Landlock %v", args[0], without), func(t *testing.T) {
				if without {
					t.Cleanup(confine.WithoutForTest())
				}
				p, s := newPlanting(t)
				run(t, p.tree, "switch", "-q", "-c", "folder")
				write(t, filepath.Join(p.tree, "dir", "kept"), "git's\n", 0o644)
				write(t, filepath.Join(p.tree, "a.txt"), "git's\n", 0o644)
				run(t, p.tree, "add", ".")
				run(t, p.tree, "commit", "-q", "-m", "folder")
				run(t, p.tree, "switch", "-q", "task")
				if _, err := s.Isolate(t.Context(), p.tree, Options{ConfigWritable: true}); err != nil {
					t.Fatal(err)
				}
				p.link(filepath.Join(p.tree, "a.txt"), "file", false)
				p.link(filepath.Join(p.tree, "dir"), "dir", false)
				before := p.outside()
				out, err := guarded(t, p.tree, args...)
				if p.outside() != before {
					t.Errorf("git %v (%v %s) changed the folder outside:\n%s", args, err, out, p.outside())
				}
			})
		}
	}
}

// A link that comes and goes while git runs leads nowhere either.
func TestLinksPlantedWhileGitRuns(t *testing.T) {
	if !confine.Available() {
		t.Skip("this system cannot keep git to a folder")
	}
	p, s := newPlanting(t)
	if _, err := s.Isolate(t.Context(), p.tree, Options{ConfigWritable: true}); err != nil {
		t.Fatal(err)
	}
	before := p.outside()
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		paths := []string{p.common + "/logs/refs/heads/task", p.own + "/logs/HEAD", p.own + "/COMMIT_EDITMSG", p.own + "/index"}
		for {
			for _, path := range paths {
				select {
				case <-stop:
					return
				default:
				}
				// Put in place in one step, as the agent would.
				if os.Symlink(filepath.Join(p.out, "file"), path+".planted") == nil && os.Rename(path, path+".kept") == nil {
					_ = os.Rename(path+".planted", path)
					_ = os.Rename(path+".kept", path)
				}
				_ = os.Remove(path + ".planted")
			}
		}
	}()
	worked := 0
	for range 40 {
		if _, err := guarded(t, p.tree, "commit", "-q", "--allow-empty", "-m", "x"); err == nil {
			worked++
		}
	}
	close(stop)
	<-done
	if p.outside() != before {
		t.Errorf("a commit changed the folder outside:\n%s", p.outside())
	}
	t.Logf("%d of 40 commits were made", worked)
}

// The configuration git reads is in the store, where a link could lead too.
func TestLinksToTheStore(t *testing.T) {
	p, s := newPlanting(t)
	if _, err := s.Isolate(t.Context(), p.tree, Options{ConfigWritable: true}); err != nil {
		t.Fatal(err)
	}
	if out, err := guarded(t, p.tree, "status"); err != nil {
		t.Fatalf("status: %v %s", err, out)
	}
	config, _ := filepath.Glob(filepath.Join(s.dir, commonsName, "*", "*", "config"))
	if len(config) != 1 {
		t.Fatalf("the store has the configurations %v", config)
	}
	want, err := os.ReadFile(config[0])
	if err != nil {
		t.Fatal(err)
	}
	message := filepath.Join(p.own, "COMMIT_EDITMSG")
	if err := errors.Join(os.Remove(message), os.Symlink(config[0], message)); err != nil {
		t.Fatal(err)
	}
	_, _ = guarded(t, p.tree, "commit", "-q", "--allow-empty", "-m", "[core]\n\tsshCommand = planted")
	if got, err := os.ReadFile(config[0]); err != nil || string(got) != string(want) {
		t.Errorf("the configuration in the store is now %q, %v", got, err)
	}
}

// Nor does what Delta Agent itself writes in a Git folder when a task starts.
func TestLinkAtTheWorktreeConfig(t *testing.T) {
	p, s := newPlanting(t)
	run(t, p.tree, "config", "extensions.worktreeConfig", "true")
	p.link(p.own+"/config.worktree", "made", false)
	before := p.outside()
	if _, err := s.Isolate(t.Context(), p.tree, Options{}); err == nil {
		t.Error("the task starts with a link in the place of its configuration")
	}
	if p.outside() != before {
		t.Errorf("the start changed the folder outside:\n%s", p.outside())
	}
}

// The limit does not cover modes, so git must not set any by name.
func TestSharedRepositoryIsNotPassedOn(t *testing.T) {
	p, s := newPlanting(t)
	if _, err := s.Isolate(t.Context(), p.tree, Options{ConfigWritable: true}); err != nil {
		t.Fatal(err)
	}
	run(t, p.tree, "config", "core.sharedRepository", "0666")
	p.link(p.own+"/COMMIT_EDITMSG", "file", false)
	before := p.outside()
	if out, err := guarded(t, p.tree, "config", "--get", "core.sharedRepository"); err == nil {
		t.Errorf("git is told to share the repository: %s", out)
	}
	_, _ = guarded(t, p.tree, "commit", "-q", "--allow-empty", "-m", "x")
	if p.outside() != before {
		t.Errorf("a commit changed the folder outside:\n%s", p.outside())
	}
}

// The git that a forge's tool starts is held too.
func TestLinksAndTheToolsGit(t *testing.T) {
	p, s := newPlanting(t)
	if _, err := s.Isolate(t.Context(), p.tree, Options{ConfigWritable: true}); err != nil {
		t.Fatal(err)
	}
	tool := filepath.Join(t.TempDir(), "tool")
	write(t, tool, "#!/bin/sh\ngit rev-parse HEAD && git update-ref refs/heads/made HEAD && git update-ref --create-reflog refs/heads/task HEAD~1\n", 0o755)
	cmd := exec.CommandContext(t.Context(), tool)
	if err := PrepareCLI(t.Context(), cmd, p.tree); err != nil {
		t.Fatal(err)
	}
	p.link(p.common+"/logs/refs/heads/task", "file", false)
	before, head := p.outside(), run(t, p.tree, "rev-parse", "HEAD")
	out, _ := cmd.CombinedOutput()
	if !strings.HasPrefix(string(out), head) || run(t, p.tree, "rev-parse", "made") != head {
		t.Errorf("the tool's git does not work: %s", out)
	}
	if confine.Available() && p.outside() != before {
		t.Errorf("the tool's git changed the folder outside:\n%s", p.outside())
	}
}

// A credential helper still saves the sign-in that it renewed, and git uses it.
func TestSignInIsRenewed(t *testing.T) {
	_, tree, s := testRepo(t)
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, password, _ := r.BasicAuth(); user != "person" || password != "renewed" {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		line := strings.Repeat("1", 40) + " refs/heads/theirs\x00\n"
		fmt.Fprintf(w, "001e# service=git-upload-pack\n0000%04x%s0000", len(line)+4, line)
	}))
	defer host.Close()
	home := realPath(t.TempDir())
	helper := filepath.Join(home, "helper")
	write(t, helper, "#!/bin/sh\ncat > '"+home+"/asked' || exit 1\necho $1 >> '"+home+"/log'\n"+
		"[ $1 != get ] || { echo renewed > '"+home+"/token' && echo username=person && echo password=$(cat '"+home+"/token'); }\n", 0o755)
	global := filepath.Join(home, "gitconfig")
	write(t, global, "[credential \""+host.URL+"\"]\n\thelper = "+helper+"\n", 0o644)
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_TERMINAL_PROMPT", "0")
	if _, err := s.Isolate(t.Context(), tree, Options{ConfigWritable: true}); err != nil {
		t.Fatal(err)
	}
	out, err := guarded(t, tree, "ls-remote", host.URL+"/a.git")
	if err != nil || !strings.Contains(out, "refs/heads/theirs") {
		t.Errorf("ls-remote = %q, %v", out, err)
	}
	log, _ := os.ReadFile(filepath.Join(home, "log"))
	if asked, _ := os.ReadFile(filepath.Join(home, "asked")); string(log) != "get\nstore\n" || !strings.Contains(string(asked), "password=renewed") {
		t.Errorf("the helper was asked %q, last for %q", log, asked)
	}
	// A failure keeps its code and its words.
	if out, err := guarded(t, tree, "ls-remote", host.URL+"x/a.git"); err == nil || !strings.Contains(err.Error(), "128") || !strings.Contains(out, "fatal") {
		t.Errorf("ls-remote of no host = %q, %v", out, err)
	}
}

// ssh makes a socket in the home folder to share its connections, and ends when
// it cannot.
func TestSSHWritesInItsOwnFolder(t *testing.T) {
	_, tree, s := testRepo(t)
	home := realPath(t.TempDir())
	program := filepath.Join(home, "my ssh")
	write(t, program, "#!/bin/sh\ntouch '"+home+"/socket' || exit 255\necho \"$GIT_PROTOCOL $*\" > '"+home+"/asked'\n"+
		"for last; do :; done\neval \"$last\"\n", 0o755)
	origin := filepath.Join(home, "it's.git")
	run(t, tree, "clone", "-q", "--bare", tree, origin)
	if _, err := s.Isolate(t.Context(), tree, Options{ConfigWritable: true}); err != nil {
		t.Fatal(err)
	}
	for name, set := range map[string]func(t *testing.T){
		"command": func(t *testing.T) { t.Setenv("GIT_SSH_COMMAND", "'"+program+"' -o Extra=yes") },
		"program": func(t *testing.T) { t.Setenv("GIT_SSH", program) },
		"setting": func(t *testing.T) {
			global := filepath.Join(home, "gitconfig")
			write(t, global, "[core]\n\tsshCommand = \"'"+program+"' -o Extra=yes\"\n", 0o644)
			t.Setenv("GIT_CONFIG_GLOBAL", global)
		},
	} {
		t.Run(name, func(t *testing.T) {
			_ = os.Remove(filepath.Join(home, "socket"))
			set(t)
			t.Setenv("GIT_SSH_VARIANT", "ssh")
			out, err := guarded(t, tree, "push", "-q", "ssh://host:22"+origin, "HEAD:refs/heads/"+name)
			if err != nil || !exists(filepath.Join(home, "socket")) {
				t.Fatalf("push: %v %s", err, out)
			}
			if got := run(t, origin, "rev-parse", name); got != run(t, tree, "rev-parse", "HEAD") {
				t.Errorf("pushed %s", got)
			}
			if out, err := guarded(t, tree, "ls-remote", "ssh://host:22"+origin); err != nil || !strings.Contains(out, "refs/heads/"+name) {
				t.Errorf("ls-remote: %v %s", err, out)
			}
			asked, _ := os.ReadFile(filepath.Join(home, "asked"))
			if !strings.HasPrefix(string(asked), "version=2 ") || !strings.Contains(string(asked), "-p 22 host") ||
				(name != "program") != strings.Contains(string(asked), "Extra=yes") {
				t.Errorf("ssh was started with %s", asked)
			}
		})
	}
}

// GnuPG locks its keys in its own folder, which the limited git cannot write.
func TestCommitsAreSigned(t *testing.T) {
	_, tree, s := testRepo(t)
	home := realPath(t.TempDir())
	program := filepath.Join(home, "gpg")
	write(t, program, "#!/bin/sh\ntouch '"+home+"/lock' || exit 2\n[ -n \"$(cat)\" ] || exit 2\necho '[GNUPG:] SIG_CREATED x' >&2\n"+
		"echo '-----BEGIN PGP SIGNATURE-----'\necho \"$@\"\n", 0o755)
	global := filepath.Join(home, "gitconfig")
	write(t, global, "[gpg]\n\tprogram = "+program+"\n[commit]\n\tgpgsign = true\n[user]\n\tsigningkey = mine\n", 0o644)
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	if _, err := s.Isolate(t.Context(), tree, Options{ConfigWritable: true}); err != nil {
		t.Fatal(err)
	}
	if out, err := guarded(t, tree, "commit", "-q", "--allow-empty", "-m", "x"); err != nil {
		t.Fatalf("commit: %v %s", err, out)
	}
	if got := run(t, tree, "cat-file", "commit", "HEAD"); !strings.Contains(got, "gpgsig") || !strings.Contains(got, "mine") || !exists(home+"/lock") {
		t.Errorf("the commit is not signed: %s", got)
	}
	// One that fails stops the commit.
	write(t, program, "#!/bin/sh\necho no key >&2\nexit 2\n", 0o755)
	if out, err := guarded(t, tree, "commit", "-q", "--allow-empty", "-m", "x"); err == nil || !strings.Contains(out, "no key") {
		t.Errorf("commit without a signature = %v %s", err, out)
	}
}
