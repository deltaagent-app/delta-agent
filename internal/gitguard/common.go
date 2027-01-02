package gitguard

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Git reads a repository's configuration again in every process it starts,
// long after audit looked at it, and an agent that can write the Git folder
// can replace the file at any moment. So a pinned command never reads that
// file: GIT_COMMON_DIR names a folder in the store, which no agent reaches.
// It holds a config file with exactly the settings that were audited, and
// links to the repository's own data. Git then writes commits, branches and
// the index where they belong.
//
// What a command writes to the configuration would stay in the store, so one
// that is there for that is refused. git branch -D does it in passing: see
// DropBranchConfig.

// linked are the parts of a shared Git folder that hold data. Left out are
// config and hooks, and the old remotes and branches folders: a file in those
// gives an address to a remote that has none in the configuration.
var linked = []string{
	"HEAD", "index", "info", "logs", "lost-found", "objects", "packed-refs", "reftable", "refs", "rr-cache",
	"shallow", "worktrees",
}

// staleLock is the age at which a config.lock in a folder of the store is one
// that a killed git left.
const staleLock = time.Minute

// commonsName is the folder of a store that holds them, one per checkout
// under one per repository.
const commonsName = "common"

func commonsOf(store, common string) string {
	return filepath.Join(store, commonsName, digest(common)[:16])
}

func ownFolder(store string, r *repository) string {
	return filepath.Join(commonsOf(store, r.common), digest(r.gitDir)[:16])
}

// commonFolder is the folder in store that stands in for r's shared Git folder
// in one command, with settings as its configuration.
func commonFolder(store string, r *repository, settings []setting) (string, error) {
	dir := ownFolder(store, r)
	links := linked
	if slices.ContainsFunc(settings, func(s setting) bool { return strings.HasPrefix(s.key, "filter.lfs.") }) {
		// Git LFS keeps its objects here, and makes the folder itself.
		links = append(slices.Clone(links), "lfs")
		if err := os.Mkdir(filepath.Join(r.common, "lfs"), 0o777); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", err
		}
	}
	// Git would change the mode of what it writes, by name, which the limit
	// does not cover: with a link put there in time, of a file elsewhere.
	settings = slices.DeleteFunc(slices.Clone(settings), func(s setting) bool { return s.key == "core.sharedrepository" })
	text := []byte(configText(settings))
	path := filepath.Join(dir, "config")
	if b, err := os.ReadFile(path); err != nil || string(b) != string(text) {
		// Replaced as a whole: another command may be reading the one before
		// it, which was audited too.
		if err := writeFile(path, text, 0o600); err != nil {
			return "", err
		}
	}
	if info, err := os.Lstat(path + ".lock"); err == nil && time.Since(info.ModTime()) > staleLock {
		_ = os.Remove(path + ".lock")
	}
	for _, name := range links {
		target, link := filepath.Join(r.common, name), filepath.Join(dir, name)
		if got, err := os.Readlink(link); err == nil && got == target {
			continue
		}
		if err := replaceLink(target, link); err != nil {
			return "", err
		}
	}
	return dir, nil
}

// replaceLink makes link lead to target, in place of whatever a command that
// was killed may have left there.
func replaceLink(target, link string) error {
	files.Lock()
	defer files.Unlock()
	if got, err := os.Readlink(link); err == nil && got == target {
		return nil // another command was first
	}
	if err := os.Remove(link); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return os.Symlink(target, link)
}

// configText writes the repository's own settings as a config file. They are
// listed with included files read in and with the file per checkout, so
// neither is named again. The person's and the system's settings Git reads
// itself.
func configText(settings []setting) string {
	var b strings.Builder
	for _, s := range settings {
		if !s.ofRepository() || s.key == "extensions.worktreeconfig" ||
			s.key == "include.path" || strings.HasPrefix(s.key, "includeif.") {
			continue
		}
		section, name, ok := strings.Cut(s.key, ".")
		if !ok {
			continue
		}
		b.WriteString("[" + section)
		if i := strings.LastIndexByte(name, '.'); i >= 0 {
			b.WriteString(` "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(name[:i]) + `"`)
			name = name[i+1:]
		}
		b.WriteString("]\n\t" + name)
		if !s.bare {
			b.WriteString(` = "` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`, "\b", `\b`).Replace(s.value) + `"`)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// asksForPaths reports whether a command prints where the repository's folders
// are, for which it needs the real ones. Such a command starts no program.
func asksForPaths(args []string, sub int) bool {
	if sub < 0 {
		return false
	}
	rest := args[sub+1:]
	switch args[sub] {
	case "worktree":
		return len(rest) > 0 && rest[0] == "list"
	case "for-each-ref":
		// Git names the main checkout after the shared folder.
		return slices.Contains(rest, worktreePathFormat)
	case "rev-parse":
		return slices.ContainsFunc(rest, func(a string) bool {
			return slices.Contains([]string{"--git-path", "--git-dir", "--absolute-git-dir", "--git-common-dir"}, a)
		})
	}
	return false
}

// worktreePathFormat has git for-each-ref print where a branch is checked out.
const worktreePathFormat = "--format=%(worktreepath)"

func makesWorktree(args []string, sub int) bool {
	return sub >= 0 && args[sub] == "worktree" && len(args) > sub+1 && args[sub+1] == "add"
}

// writesConfig reports whether a command is there to change the configuration.
func writesConfig(args []string, sub int) bool {
	if sub < 0 {
		return false
	}
	rest := args[sub+1:]
	has := func(words ...string) bool {
		return slices.ContainsFunc(rest, func(a string) bool {
			name, _, _ := strings.Cut(a, "=")
			return slices.Contains(words, name)
		})
	}
	switch args[sub] {
	case "config":
		return !has("--get", "--get-all", "--get-regexp", "--get-urlmatch", "--list", "-l", "get", "list")
	case "remote":
		return has("add", "rename", "remove", "rm", "set-head", "set-branches", "set-url")
	case "push":
		return has("-u", "--set-upstream")
	case "branch":
		return has("-u", "--set-upstream-to", "--unset-upstream", "--edit-description")
	}
	return false
}

// DropBranchConfig takes the configuration of a branch that was deleted out of
// the repository that holds dir, which git branch -D does itself where the
// repository is not pinned.
//
// git renames a new file over the old one. A container that has the file
// mounted read-only would lose the mount and could write it (Repo.Mounts), so
// the file is changed in place (overwrite). An agent may be writing in the Git
// folder: what is written comes from the file that is open, so that nothing
// put there meanwhile leads the change somewhere else.
func DropBranchConfig(ctx context.Context, dir, branch string) error {
	p, err := resolve(ctx, dir, false)
	if err != nil || !p.pinned || p.repo == nil {
		return err
	}
	root, err := openCommon(p.repo.common)
	if err != nil {
		return err
	}
	defer root.Close()
	// The lock that git takes.
	lock, err := root.OpenFile("config.lock", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666)
	if err != nil {
		return err
	}
	renamed := false
	defer func() {
		_ = lock.Close()
		if !renamed {
			_ = root.Remove("config.lock")
		}
	}()
	info, err := root.Lstat("config")
	if err != nil || !info.Mode().IsRegular() {
		return err
	}
	f, err := root.OpenFile("config", os.O_RDWR, 0)
	inPlace := err == nil
	if errors.Is(err, fs.ErrPermission) {
		// The agent user's git made the file. No container has it mounted.
		f, err = root.Open("config")
	}
	if err != nil {
		return err
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) {
		return errors.Join(err, errors.New("git config: the file was replaced meanwhile"))
	}
	text, err := io.ReadAll(f)
	if err != nil {
		return err
	}
	next, err := withoutSection(ctx, p.store, text, "branch."+branch)
	if err != nil || bytes.Equal(next, text) {
		return err
	}
	if inPlace {
		return overwrite(f, next, len(text))
	}
	if _, err := lock.Write(next); err != nil {
		return err
	}
	if err := errors.Join(lock.Close(), root.Chmod("config.lock", info.Mode().Perm())); err != nil {
		return err
	}
	err = root.Rename("config.lock", "config")
	renamed = err == nil
	return err
}

// overwrite puts text in f, whose own text is size bytes long. Git reads
// without the lock, so f is a whole config file after each of the two steps:
// one write with empty lines up to the old length, then the cut. A reader in
// the middle of that one write can still see both texts, which a rename rules
// out. It then fails or misses a setting once, where a lost mount would stay
// lost for the rest of the run.
func overwrite(f *os.File, text []byte, size int) error {
	padded := text
	if n := size - len(text); n > 0 {
		padded = append(slices.Clone(text), bytes.Repeat([]byte("\n"), n)...)
	}
	if _, err := f.WriteAt(padded, 0); err != nil {
		return err
	}
	return f.Truncate(int64(len(text)))
}

// InheritConfig gives tree, a worktree just made from the checkout in dir, the
// settings that checkout has for itself alone, such as a sparse checkout. git
// worktree add does so where the repository is not pinned.
func InheritConfig(ctx context.Context, dir, tree string) error {
	p, err := resolve(ctx, dir, false)
	if err != nil || !p.pinned || p.repo == nil {
		return err
	}
	var own []setting
	extended := false
	for _, s := range p.settings {
		if s.ofRepository() && s.key == "extensions.worktreeconfig" {
			extended = true
		}
		// As git does: these two are about the one checkout.
		if s.scope == "worktree" && s.key != "core.bare" && s.key != "core.worktree" {
			own = append(own, s)
		}
	}
	if !extended || len(own) == 0 {
		return nil
	}
	r, err := discover(realPath(tree))
	if err != nil {
		return err
	}
	if r == nil || r.common != p.repo.common || r.gitDir == r.common {
		return fmt.Errorf("%s is not a worktree of %s", tree, p.repo.top)
	}
	rel, err := filepath.Rel(r.common, r.gitDir)
	if err != nil {
		return err
	}
	root, err := openCommon(r.common)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := root.OpenFile(filepath.Join(rel, "config.worktree"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = f.WriteString(configText(own))
	return errors.Join(err, f.Close())
}

// openCommon opens the shared Git folder common to write in it, the recorded
// one and not one that was put in its place.
func openCommon(common string) (*os.Root, error) {
	c, err := registry.sharedNow(common)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(common)
	if err != nil || c == nil || c.Inode == 0 {
		return root, err
	}
	if info, err := root.Stat("."); err != nil || inodeOf(info) != c.Inode {
		_ = root.Close()
		return nil, changed(common, "it is not the folder that was there when its task started", c.file())
	}
	return root, nil
}

// withoutSection is the config file text without section. git edits a copy in
// store, which the agent cannot reach.
func withoutSection(ctx context.Context, store string, text []byte, section string) ([]byte, error) {
	tmp, err := os.MkdirTemp(store, ".tmp-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	path := filepath.Join(tmp, "config")
	if err := os.WriteFile(path, text, 0o600); err != nil {
		return nil, err
	}
	if msg, err := exec.CommandContext(ctx, "git", "config", "--file", path, "--remove-section", section).CombinedOutput(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 128 {
			return nil, fmt.Errorf("git config: %w: %s", err, strings.TrimSpace(string(msg)))
		}
		// The branch had none.
	}
	return os.ReadFile(path)
}
