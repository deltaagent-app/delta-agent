// Package gitguard builds the host's Git commands for folders a task's agent
// writes in, so that what the agent put there is never run by them,
// and leads them nowhere else.
//
// Git takes the names of programs to run from the repository it finds: its
// config (drivers, filters, monitors, hooks) and its hooks folder. Which
// repository that is, it reads from the folder itself. Four rules follow:
//
//   - The repository of a task's workspace is recorded when the task starts
//     (Store). A workspace whose .git no longer leads there is refused with
//     ErrChanged, never followed.
//   - Where a container or a separate user holds the agent (an isolated
//     workspace), Git is told which repository to use instead of looking for
//     it, and the repository's configuration counts only when it names nothing
//     to run or was there before the agent. Of the hooks only Git LFS's run
//     (audit.go). Git reads the configuration that was audited from a folder of
//     the server's own, never from the one the agent can write (common.go). A
//     container's read-only mounts change none of this: see Repo.Mounts.
//   - Git changes files only in the repository and the checkout it was told to
//     use, whatever a link there leads to (limits.go).
//   - No command enters a nested repository (rewrite.go). This one holds for
//     every folder.
//
// An agent that is not isolated runs as the operator: there is no boundary to
// keep, and a repository without records behaves exactly as plain Git does,
// apart from the last rule.
package gitguard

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
)

// ErrChanged means a folder's repository is not the one recorded for it, or
// that it was given configuration which would run a program. Nothing was run.
var ErrChanged = errors.New("the Git repository of this folder was changed")

// changed is an ErrChanged with its reason. record is the file that holds
// what was recorded; a person who made the change deletes it to accept it.
func changed(folder, reason, record string) error {
	msg := fmt.Errorf("%w: %s: %s. Delta Agent runs no Git there. Put it back as it was", ErrChanged, folder, reason)
	if record == "" {
		return msg
	}
	return fmt.Errorf("%w, or, if you made the change yourself, delete %s", msg, record)
}

// Command is git -C dir args..., not started. Its environment is set where
// the repository is pinned: add to it with append(cmd.Environ(), ...), never
// from os.Environ.
func Command(ctx context.Context, dir string, args ...string) (*exec.Cmd, error) {
	sub := subcommand(args)
	p, err := resolve(ctx, dir, sub >= 0 && args[sub] == "init")
	if err != nil {
		return nil, err
	}
	if p.repo != nil && writesConfig(args, sub) {
		return nil, fmt.Errorf("git %s in %s: what this writes to the configuration would be lost", args[sub], dir)
	}
	if p.repo != nil && asksForPaths(args, sub) {
		p.env = append(p.repo.env(p.repo.common), "GIT_NO_LAZY_FETCH=1")
	}
	if p.repo != nil && makesWorktree(args, sub) {
		// The first one: git does not make the folder that a link leads to.
		if err := os.Mkdir(filepath.Join(p.repo.common, "worktrees"), 0o777); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	full := append([]string{"-C", dir}, alwaysConfig...)
	for _, c := range p.config {
		full = append(full, "-c", c)
	}
	rewritten := rewrite(args, sub)
	cmd := exec.CommandContext(ctx, "git", append(full, rewritten...)...)
	if len(p.env) > 0 {
		cmd.Env = append(os.Environ(), p.env...)
	}
	if err := p.confine(cmd, rewritten, sub); err != nil {
		return nil, err
	}
	return cmd, nil
}

// PrepareCLI makes cmd, a forge's command line tool that runs git itself, work
// on dir's repository. In a pinned one it gets an empty folder as its work
// tree: the git it starts is not ours to tell to stay out of nested
// repositories.
func PrepareCLI(ctx context.Context, cmd *exec.Cmd, dir string) error {
	p, err := resolve(ctx, dir, false)
	if err != nil {
		return err
	}
	cmd.Dir = dir
	if !p.pinned {
		return nil
	}
	empty := filepath.Join(p.store, "empty")
	if err := os.MkdirAll(empty, 0o700); err != nil {
		return err
	}
	cmd.Dir = empty
	cmd.Env = append(cmd.Environ(), p.env...)
	if p.worktree {
		cmd.Env = append(cmd.Env, "GIT_WORK_TREE="+empty)
	}
	// Later entries win, so ours go after any the operator's environment has.
	n, _ := strconv.Atoi(os.Getenv("GIT_CONFIG_COUNT"))
	cmd.Env = append(cmd.Env, fmt.Sprintf("GIT_CONFIG_COUNT=%d", n+len(p.config)))
	for i, c := range p.config {
		key, value, _ := strings.Cut(c, "=")
		cmd.Env = append(cmd.Env, fmt.Sprintf("GIT_CONFIG_KEY_%d=%s", n+i, key), fmt.Sprintf("GIT_CONFIG_VALUE_%d=%s", n+i, value))
	}
	return p.confineCLI(cmd)
}

// Belongs reports whether the checkout at path, which the repository that
// holds dir lists as its own, leads back to that repository. A listing is a
// file in the repository's folder, which an isolated agent can write, so it
// may name any folder. Without an isolated agent it is always true.
func Belongs(dir, path string) bool {
	r, err := discover(realPath(dir))
	if err != nil || r == nil {
		return true
	}
	common, guarded := guardedCommon(r)
	if !guarded {
		return true
	}
	c, err := discover(realPath(path))
	if err != nil || c == nil {
		return false
	}
	got, _ := guardedCommon(c)
	return got == common && (c.bare || c.top == realPath(path))
}

// AgentWrites reports whether address, a remote's as seen from dir, is a
// folder on this machine that an isolated agent can write in.
func AgentWrites(dir, address string) bool {
	path, isFile := strings.CutPrefix(address, "file://")
	if !isFile && networkURL(address) {
		return false
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(realPath(dir), path)
	}
	// Git tries the name with .git behind it too.
	return registry.agentWrites(realPath(path)) || registry.agentWrites(realPath(filepath.Clean(path)+".git"))
}

// plan is how one command reaches its repository.
type plan struct {
	// pinned means env names the repository; worktree that it names the work
	// tree too (a bare repository has none).
	pinned, worktree bool
	env              []string
	// config are the -c values of the command.
	config []string
	// store is the folder of the records the plan follows from.
	store string
	// repo is the repository env names, nil when that is none at all.
	repo *repository
	// settings is repo's audited configuration.
	settings []setting
	// initIn is the isolated workspace that git init makes a repository in.
	initIn string
}

// noRepository is a Git folder that cannot exist.
var noRepository = filepath.Join(os.DevNull, "none")

// resolve decides which repository a command in dir works on, and refuses a
// folder whose repository is not the recorded one. init says that the
// command makes a repository where there is none.
func resolve(ctx context.Context, dir string, init bool) (plan, error) {
	if inTaskFolder(dir) {
		return plan{}, changed(dir, "it is in the Git folder of a task, where its agent writes", "")
	}
	if registry.empty() {
		return plan{}, nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return plan{}, err
	}
	real, err := filepath.EvalSymlinks(abs)
	lexical := registry.lexical(abs)
	if err != nil {
		if lexical != nil {
			return plan{}, fmt.Errorf("git: %w", err)
		}
		return plan{}, nil // git says that the folder is not there
	}
	if lexical != nil && !within(real, lexical.Path) {
		return plan{}, changed(dir, "it leads out of the workspace "+lexical.Path, "")
	}
	ws := registry.workspaceOf(real)
	if ws == nil {
		return resolveElsewhere(ctx, real)
	}
	if err := ws.verify(); err != nil {
		if ws.forgotten() {
			return resolve(ctx, dir, init)
		}
		return plan{}, err
	}
	if !ws.Isolated {
		return resolveElsewhere(ctx, real)
	}
	// A repository below the workspace's own: the agent may have made it.
	for d := real; d != ws.Path; d = filepath.Dir(d) {
		r, err := repositoryAt(d)
		if err != nil {
			return plan{}, changed(d, err.Error(), "")
		}
		if r != nil {
			return pinFound(ctx, r)
		}
	}
	if ws.Kind != kindNone {
		return pin(ctx, ws.repository())
	}
	r, err := discover(ws.Path)
	if err != nil {
		return plan{}, changed(ws.Path, err.Error(), ws.file())
	}
	if r != nil {
		return pinFound(ctx, r)
	}
	if init {
		return plan{initIn: ws.Path, store: ws.store}, nil
	}
	return plan{pinned: true, env: []string{"GIT_DIR=" + noRepository}, store: ws.store}, nil
}

// resolveElsewhere is resolve for a folder outside every isolated workspace.
// Its repository may still be one that an isolated agent shares: a linked
// worktree's commits go to the main checkout's .git.
func resolveElsewhere(ctx context.Context, real string) (plan, error) {
	r, err := discover(real)
	if err != nil || r == nil {
		return plan{}, nil // git reports it
	}
	if _, guarded := guardedCommon(r); guarded || registry.agentWrites(r.gitDir) || registry.agentWrites(r.common) {
		return pinFound(ctx, r)
	}
	return plan{}, nil
}

// pinFound pins a repository that was found by looking rather than recorded:
// one that shares a guarded Git folder, or a self-contained one in a folder
// the agent writes.
func pinFound(ctx context.Context, r *repository) (plan, error) {
	if common, guarded := guardedCommon(r); guarded {
		if r.common != common {
			return plan{}, changed(r.top, "its Git folder names another repository", "")
		}
		return pin(ctx, r)
	}
	if r.common != r.gitDir || (r.kind != kindDir && !r.bare) {
		return plan{}, changed(r.top, "its .git names a Git folder that an agent can write", "")
	}
	return pin(ctx, r)
}

// pin is the plan for r, with its configuration audited.
func pin(ctx context.Context, r *repository) (plan, error) {
	p := plan{pinned: true, worktree: !r.bare, store: registry.storeFor(r), repo: r}
	a, err := audit(ctx, r)
	if err != nil {
		return plan{}, err
	}
	p.settings = a.settings
	common, err := commonFolder(p.store, r, a.settings)
	if err != nil {
		return plan{}, fmt.Errorf("git: prepare configuration: %w", err)
	}
	p.env = r.env(common)
	dir, err := wrapHooks(p.store, a.hooks)
	if err != nil {
		return plan{}, fmt.Errorf("git: prepare hooks: %w", err)
	}
	// A monitor only saves time, and its value may name a script of the work
	// tree. Cleaning up would go on after the command; the git of the agent
	// and of the person does it.
	p.config = []string{"core.fsmonitor=false", "core.hooksPath=" + dir, "gc.auto=0", "maintenance.auto=false"}
	for _, name := range a.skip {
		p.config = append(p.config, "hook."+name+".enabled=false")
	}
	return p, nil
}

// realPath is path with its symlinks resolved, or cleaned when it is gone.
func realPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return filepath.Clean(path)
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r
	}
	return abs
}

// within reports whether path is root or below it.
func within(path, root string) bool {
	if root == "" {
		return false
	}
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
