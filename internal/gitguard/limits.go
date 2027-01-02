package gitguard

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"deltaagent.app/delta-agent/internal/confine"
)

// Git follows links to most of what it writes, and an isolated agent can put
// one anywhere in the folders it writes in. So a pinned command can change
// files in the repository and its checkout only: the kernel sees to it
// (package confine). Where that is not possible, in a system without Landlock,
// the Git folder is searched for links that lead out of it before each
// command. An agent that puts one there while git runs is then not stopped.
//
// Nothing of a store can be changed but its folder for temporary files: the
// configuration git reads is next to it, and a link could lead there too.

// The folders for git's temporary files, in a store, and for the scripts that
// stand in for a program, in what it keeps for one checkout.
const (
	tempName = "tmp"
	binName  = "bin"
)

// limits are what a command on p's repository may change, without what its
// arguments name.
func (p plan) limits() confine.Limits {
	l := confine.Limits{Write: []string{filepath.Join(p.store, tempName)}}
	if p.repo == nil {
		l.Write = append(l.Write, p.initIn)
		return l
	}
	l.Write = append(l.Write, p.repo.common)
	if !within(p.repo.gitDir, p.repo.common) {
		l.Write = append(l.Write, p.repo.gitDir)
	}
	if p.worktree {
		l.Write = append(l.Write, p.repo.top)
	}
	// A person may keep the files of Git LFS elsewhere.
	if dir := p.last("lfs.storage"); filepath.IsAbs(dir) {
		l.Write = append(l.Write, realPath(dir))
	}
	return l
}

// confine keeps cmd, which is git with args after its options, to p's
// repository. sub is the place of the subcommand in args.
func (p plan) confine(cmd *exec.Cmd, args []string, sub int) error {
	// git credential only starts the person's helpers.
	if p.repo == nil && p.initIn == "" || sub < 0 || args[sub] == "credential" {
		return nil
	}
	if !confine.Available() {
		return p.searchLinks()
	}
	temp, err := p.temp()
	if err != nil {
		return err
	}
	cmd.Env = append(cmd.Environ(), "TMPDIR="+temp)
	l := p.limits()
	write, removeIn := namedFolders(args, sub)
	l.Write, l.RemoveIn = append(l.Write, write...), removeIn
	if err := p.outside(&l, cmd.Env, args, sub); err != nil {
		return err
	}
	return confine.Git(cmd, l, len(cmd.Args)-1-len(args)+sub)
}

// confineCLI makes the git that cmd starts, a forge's tool, one that is kept to
// p's repository.
func (p plan) confineCLI(cmd *exec.Cmd) error {
	if p.repo == nil {
		return nil
	}
	if !confine.Available() {
		// Reading is all that the tools do with git, which then writes nothing.
		cmd.Env = append(cmd.Env, "GIT_OPTIONAL_LOCKS=0")
		return p.searchLinks()
	}
	git, err := exec.LookPath("git")
	if err != nil {
		return nil // the tool says so, if it needs one
	}
	temp, err := p.temp()
	if err != nil {
		return err
	}
	script, err := confine.Script(git, temp, p.limits())
	if err != nil {
		return err
	}
	dir := p.bin()
	if err := putScript(filepath.Join(dir, "git"), script); err != nil {
		return err
	}
	cmd.Env = append(cmd.Env, "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return nil
}

// bin is the folder in the store for the scripts that p's commands start.
func (p plan) bin() string { return filepath.Join(ownFolder(p.store, p.repo), binName) }

// temp is the store's folder for temporary files.
func (p plan) temp() (string, error) {
	dir := filepath.Join(p.store, tempName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("git: temporary files: %w", err)
	}
	return dir, nil
}

// reaches reports whether the subcommand may reach a remote: one that is there
// to, or any at all where Git LFS or a partial clone can fetch what is missing.
func (p plan) reaches(sub string) bool {
	return slices.Contains([]string{"fetch", "pull", "push", "ls-remote"}, sub) ||
		slices.ContainsFunc(p.settings, func(s setting) bool {
			return strings.HasPrefix(s.key, "filter.lfs.") || s.key == "extensions.partialclone" || strings.HasSuffix(s.key, ".promisor")
		})
}

// signs reports whether the subcommand makes commits or shows them, and the
// settings or its options ask for signatures.
func (p plan) signs(args []string, sub int) bool {
	return slices.Contains([]string{"commit", "commit-tree", "merge", "pull", "push", "rebase", "cherry-pick", "revert", "tag", "log", "show"}, args[sub]) &&
		(slices.Contains(args, "-S") || slices.ContainsFunc(p.settings, func(s setting) bool {
			return slices.Contains([]string{"commit.gpgsign", "tag.gpgsign", "push.gpgsign", "log.showsignature", "merge.verifysignatures"}, s.key)
		}))
}

// last is the value git uses of the keys, "" when none is set.
func (p plan) last(keys ...string) string {
	value := ""
	for _, s := range p.settings {
		if slices.Contains(keys, s.key) {
			value = s.value
		}
	}
	return value
}

// outside adds to l the programs that the command may need and that write in
// the person's home folder. The settings that name them were audited.
func (p plan) outside(l *confine.Limits, env, args []string, sub int) error {
	add := func(name string, o confine.Outside) error {
		o.StandIn = filepath.Join(p.bin(), name)
		l.Outside = append(l.Outside, o)
		return putScript(o.StandIn, confine.StandIn(o.Kind))
	}
	if p.reaches(args[sub]) {
		l.SignIn = slices.ContainsFunc(p.settings, func(s setting) bool {
			return strings.HasPrefix(s.key, "credential.") && strings.HasSuffix(s.key, "helper")
		})
		variable := func(name string) string {
			value := ""
			for _, e := range env {
				if v, ok := strings.CutPrefix(e, name+"="); ok {
					value = v
				}
			}
			return value
		}
		// In the order in which git looks.
		o := confine.Outside{Kind: confine.SSH, Program: cmp.Or(variable("GIT_SSH_COMMAND"), p.last("core.sshcommand")), Shell: true}
		if o.Program == "" {
			o.Program, o.Shell = cmp.Or(variable("GIT_SSH"), "ssh"), false
		}
		// Git tells by the name which options the program takes, and asks one
		// that it does not know.
		name := o.Program
		if fields := strings.Fields(name); o.Shell && len(fields) > 0 {
			name = fields[0]
		}
		if name = filepath.Base(name); !slices.Contains([]string{"ssh", "plink", "tortoiseplink"}, name) {
			name = "other-ssh"
		}
		if err := add(name, o); err != nil {
			return err
		}
	}
	if !p.signs(args, sub) {
		return nil
	}
	for _, o := range []confine.Outside{
		{Kind: "openpgp", Program: cmp.Or(p.last("gpg.program", "gpg.openpgp.program"), "gpg")},
		{Kind: "x509", Program: cmp.Or(p.last("gpg.x509.program"), "gpgsm")},
	} {
		if rest, ok := strings.CutPrefix(o.Program, "~/"); ok {
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			o.Program = filepath.Join(home, rest)
		}
		if err := add(o.Kind, o); err != nil {
			return err
		}
	}
	return nil
}

// putScript makes path the script text.
func putScript(path, text string) error {
	if b, err := os.ReadFile(path); err == nil && string(b) == text {
		return nil
	}
	return writeFile(path, []byte(text), 0o700)
}

// namedFolders are the folders outside the repository that a command is there
// to change: a worktree, or where a bundle goes. The server names them.
func namedFolders(args []string, sub int) (write, removeIn []string) {
	rest := args[sub+1:]
	if len(rest) == 0 {
		return nil, nil
	}
	for _, a := range rest[1:] {
		if !filepath.IsAbs(a) {
			continue
		}
		parent := realPath(filepath.Dir(a))
		switch args[sub] + " " + rest[0] {
		case "worktree add":
			write = append(write, filepath.Join(parent, filepath.Base(a)))
		case "worktree remove":
			// The folder itself goes too.
			write = append(write, filepath.Join(parent, filepath.Base(a)))
			removeIn = append(removeIn, parent)
		case "bundle create":
			// Git writes next to the file first.
			write = append(write, parent)
		}
	}
	return write, removeIn
}

var unlimited sync.Once

// notWritten are the parts of a Git folder that git only reads, by their place
// in it, or that a pinned command does not use. A person may keep them
// elsewhere.
var notWritten = []string{
	"config", "hooks", "modules", "worktrees", "description", "info/exclude", "info/attributes", "info/grafts",
	"objects/info/alternates",
}

// writtenIn are the folders of a Git folder that git writes in. Another tool may
// keep one of its own there, with any links.
var writtenIn = []string{
	"refs", "logs", "objects", "info", "lfs", "rr-cache", "reftable", "sequencer", "rebase-merge", "rebase-apply",
}

// searchLinks refuses a repository with a link that leads out of its Git
// folder, in a place where git writes.
func (p plan) searchLinks() error {
	unlimited.Do(func() {
		slog.Warn("git guard: this system cannot keep git to a repository (Landlock, Linux 5.19 or later); " +
			"links that lead out of it are searched for before each command instead")
	})
	if p.repo == nil {
		return nil // no repository yet
	}
	dirs := []string{p.repo.common}
	if p.repo.gitDir != p.repo.common {
		dirs = append(dirs, p.repo.gitDir)
	}
	for _, dir := range dirs {
		err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil // git or the agent just removed it
			}
			if err != nil {
				return changed(p.repo.top, "its Git folder cannot be read: "+err.Error(), "")
			}
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if slices.Contains(notWritten, rel) {
				if e.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if e.IsDir() && rel != "." && !strings.Contains(rel, "/") && !slices.Contains(writtenIn, rel) {
				return fs.SkipDir
			}
			if e.Type()&fs.ModeSymlink != 0 {
				real, err := filepath.EvalSymlinks(path)
				if err == nil && (within(real, p.repo.common) || within(real, p.repo.gitDir)) {
					return nil
				}
				return changed(p.repo.top, path+" is a link that leads out of the Git folder", "")
			}
			// The objects themselves are never written in place.
			if name, ok := strings.CutPrefix(rel, "objects/"); ok && e.IsDir() && len(name) == 2 {
				return fs.SkipDir
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}
