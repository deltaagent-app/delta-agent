package gitguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
)

// Folder is the name of a store's folder in a data directory.
const Folder = "git-guard"

// Store keeps the records of one data directory. The records themselves are
// process-wide, since Git is called from functions that know only a folder;
// a store adds to them and writes them down for the next process.
type Store struct {
	dir string
}

// workspace is the record of a folder a task works in.
type workspace struct {
	// Path has its symlinks resolved. Inode is the folder's: another one at
	// the same path is the operator's doing, as an isolated agent cannot
	// replace the folder it was given, and ends the record.
	Path  string `json:"path"`
	Inode uint64 `json:"inode,omitempty"`
	// Kind is what .git was; Target what a link said and GitInode the Git
	// folder's identity when .git is or leads to one.
	Kind     string `json:"kind"`
	Target   string `json:"target,omitempty"`
	GitInode uint64 `json:"git_inode,omitempty"`
	Top      string `json:"top,omitempty"`
	GitDir   string `json:"git_dir,omitempty"`
	Common   string `json:"common_dir,omitempty"`
	// Isolated means an agent in a container or under another user works
	// here. It is never taken back: what such an agent left stays.
	Isolated bool `json:"isolated,omitempty"`

	store string
}

// shared is the record of a shared Git folder an isolated agent writes in. It
// outlives the workspaces, as what the agent left there does.
type shared struct {
	Path  string `json:"path"`
	Inode uint64 `json:"inode,omitempty"`
	// ConfigWritable means the agent can write the config file and the hooks
	// folder too, which a container mounts read-only.
	ConfigWritable bool `json:"config_writable,omitempty"`
	// Accepted are digests of the configuration that names programs, from
	// before the agent could write it.
	Accepted []string `json:"accepted,omitempty"`

	store string
}

// record is one file of a store.
type record struct {
	Workspace *workspace `json:"workspace,omitempty"`
	Shared    *shared    `json:"shared,omitempty"`
}

// records holds every open store's records. The values are never changed in
// place.
type records struct {
	mu         sync.RWMutex
	workspaces map[string]*workspace
	shared     map[string]*shared
}

var registry = records{workspaces: map[string]*workspace{}, shared: map[string]*shared{}}

// Open reads the records in dir, which is made when the first one is written.
// Records of folders that are gone or were replaced are dropped, but not when
// an agent can have done that: it could put the folder back later.
func Open(dir string) (*Store, error) {
	s := &Store{dir: dir}
	taskFolders.Store(realPath(s.tasksDir()), true)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return s, fmt.Errorf("git guard: %w", err)
	}
	var failed error
	var replaced []*shared
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		path := filepath.Join(dir, e.Name())
		b, err := os.ReadFile(path)
		var rec record
		if err == nil {
			err = json.Unmarshal(b, &rec)
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("git guard: read %s: %w", path, err))
			continue
		}
		switch {
		case rec.Workspace != nil && same(rec.Workspace.Path, rec.Workspace.Inode):
			rec.Workspace.store = dir
			registry.putWorkspace(rec.Workspace)
		case rec.Shared != nil && same(rec.Shared.Path, rec.Shared.Inode):
			rec.Shared.store = dir
			registry.putShared(rec.Shared)
		case rec.Shared != nil:
			rec.Shared.store = dir
			replaced = append(replaced, rec.Shared)
		default:
			_ = os.Remove(path)
		}
	}
	for _, c := range replaced { // now that every workspace is known
		if registry.agentWrites(filepath.Dir(c.Path)) {
			registry.putShared(c)
		} else {
			_ = os.Remove(c.file())
		}
	}
	return s, failed
}

// same reports whether the folder at path is the one with the inode ino.
func same(path string, ino uint64) bool {
	if info, err := os.Lstat(path); err != nil || !info.IsDir() {
		return false
	}
	return ino == 0 || inode(path) == ino
}

// Created records the linked worktree Delta Agent has just made at path. Any
// earlier record of the path was of a checkout that is gone.
func (s *Store) Created(path string) error {
	if s == nil {
		return nil
	}
	real := realPath(path)
	r, err := repositoryAt(real)
	if err != nil || r == nil {
		return fmt.Errorf("git guard: record %s: no repository there (%v)", path, err)
	}
	return s.saveWorkspace(newWorkspace(real, r, false))
}

// Adopt records the linked worktree at path when it has no record: one from
// before there were any, or one a crash left. repo is the project's checkout
// it belongs to, "" when that is not known. A folder that cannot be one of
// its linked worktrees is recorded as refused.
func (s *Store) Adopt(path, repo string) error {
	if s == nil {
		return nil
	}
	real := realPath(path)
	if ws := registry.workspaceAt(real); ws != nil {
		return ws.verify()
	}
	r, err := repositoryAt(real)
	if err == nil && r == nil {
		return nil
	}
	if err == nil && r.kind == kindFile {
		if _, statErr := os.Lstat(r.gitDir); errors.Is(statErr, fs.ErrNotExist) {
			return nil // its repository is gone, which git says better
		}
	}
	if err != nil || !r.linkedTo(repo) {
		ws := &workspace{Path: real, Inode: inode(real), Kind: kindFile, Top: real}
		if err := s.saveWorkspace(ws); err != nil {
			return err
		}
		return registry.workspaceAt(real).verify()
	}
	return s.saveWorkspace(newWorkspace(real, r, false))
}

// linkedTo reports whether r, found at a worktree nobody recorded, is a linked
// worktree of repo, or of another repository that is not one an agent could
// have made: a project's folder can have changed since.
func (r *repository) linkedTo(repo string) bool {
	main := mainOf(r.gitDir)
	if r.kind != kindFile || main == "" || r.common != main {
		return false
	}
	if back, err := readSmall(filepath.Join(r.gitDir, "gitdir")); err != nil || filepath.IsAbs(back) && realPath(filepath.Dir(back)) != r.top {
		return false
	}
	if repo != "" {
		if p, err := discover(realPath(repo)); err == nil && p != nil && p.common == r.common {
			return true
		}
	}
	// Among the worktrees, and in a Git folder, is where agents write.
	if within(main, filepath.Dir(r.top)) || registry.agentWrites(main) && registry.sharedAt(main) == nil {
		return false
	}
	for d := filepath.Dir(main); filepath.Dir(d) != d; d = filepath.Dir(d) {
		if isGitDir(d) && !within(main, filepath.Join(d, "modules")) {
			return false
		}
	}
	return true
}

// Forget drops the records of a workspace that was removed.
func (s *Store) Forget(path string) {
	if s == nil {
		return
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return
	}
	for _, p := range []string{abs, filepath.Join(realPath(filepath.Dir(abs)), filepath.Base(abs))} {
		if ws := registry.dropWorkspace(p); ws != nil {
			_ = os.Remove(ws.file())
			_ = os.RemoveAll(ownFolder(ws.store, ws.repository()))
		}
		if c := registry.dropShared(filepath.Join(p, ".git")); c != nil {
			_ = os.Remove(c.file())
			_ = os.RemoveAll(commonsOf(c.store, c.Path))
		}
	}
	files.Lock()
	defer files.Unlock()
	// Only folders that are empty go.
	commons := filepath.Join(s.dir, commonsName)
	entries, _ := os.ReadDir(commons)
	for _, e := range entries {
		_ = os.Remove(filepath.Join(commons, e.Name()))
	}
	_ = os.Remove(commons)
	_ = os.Remove(s.dir)
}

// Options say how an agent is held.
type Options struct {
	// ConfigWritable means nothing keeps the agent from writing the
	// repository's config and hooks: it runs as another user with access to
	// the whole Git folder, not in a container.
	ConfigWritable bool
}

// Repo is the repository of an isolated workspace.
type Repo struct {
	// CommonDir is the Git folder to share with the agent, "" when the
	// workspace has no repository. Outside says that it is not in the
	// workspace.
	CommonDir string
	Outside   bool
	// Mounts put the parts of the repository that only the host may change in
	// a container, in order, on top of the workspace and CommonDir.
	Mounts []Mount
}

// Mount is a path of the host and where the container sees it.
type Mount struct {
	Source, Target string
	ReadOnly       bool
}

// Isolate is called before an isolated agent gets dir. The first time it
// records dir's repository; afterwards it refuses a dir whose .git leads to
// another one.
func (s *Store) Isolate(ctx context.Context, dir string, opts Options) (*Repo, error) {
	ws, err := s.isolate(ctx, dir, opts)
	if err != nil {
		return nil, err
	}
	if ws == nil {
		return &Repo{}, nil
	}
	return ws.repo(ctx, dir)
}

// isolate records dir's workspace for Isolate. It is nil when the repository
// there is one the host's Git refuses.
func (s *Store) isolate(ctx context.Context, dir string, opts Options) (*workspace, error) {
	if s == nil {
		return nil, errors.New("git guard: no store")
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("git guard: %w", err)
	}
	ws := registry.workspaceAt(real)
	if ws != nil {
		if err := ws.verify(); err != nil {
			if ws = ws.accepted(); ws == nil {
				return nil, err
			}
		}
	}
	if ws == nil || ws.Kind == kindNone {
		r, err := discover(real)
		if err != nil {
			return nil, changed(dir, err.Error(), "")
		}
		switch {
		case r == nil:
			ws = &workspace{Path: real, Inode: inode(real), Kind: kindNone}
		case ws == nil:
			if err := r.firstSight(dir); err != nil {
				return nil, err
			}
			ws = newWorkspace(real, r, true)
		default:
			// The repository was made since, by the agent or by a person.
			// It is taken over once nothing in it would run a program;
			// until then the host's Git refuses it and it needs no
			// protection from this agent.
			if _, err := pinFound(ctx, r); err != nil {
				slog.Warn("git guard: a repository made during a task is not used", "folder", dir, "err", err)
				return nil, nil
			}
			ws = newWorkspace(real, r, true)
		}
	}
	next := *ws
	next.Isolated = true
	if next.Common != "" {
		if err := s.share(ctx, next.repository(), opts, false); err != nil {
			return nil, err
		}
	}
	if err := s.saveWorkspace(&next); err != nil {
		return nil, err
	}
	return &next, nil
}

// firstSight checks a repository that is about to be recorded for what no
// ordinary one has.
func (r *repository) firstSight(dir string) error {
	switch {
	case r.kind == kindFile && within(r.gitDir, realPath(dir)):
		return changed(dir, "its .git file names a Git folder inside the workspace", "")
	case r.common != r.gitDir && r.common != mainOf(r.gitDir):
		return changed(dir, "its Git folder names another repository", "")
	}
	if r.common != r.gitDir {
		if _, err := os.Lstat(filepath.Join(r.common, "commondir")); err == nil {
			return changed(dir, "its Git folder names another repository", "")
		}
	}
	return nil
}

// share records r's shared Git folder before an isolated agent gets it. What
// counts as accepted is what was there before an agent could write it.
// replaced says that a person put another folder there.
func (s *Store) share(ctx context.Context, r *repository, opts Options, replaced bool) error {
	old, err := registry.sharedNow(r.common)
	if err != nil && !replaced {
		return err
	}
	next := &shared{Path: r.common, Inode: inode(r.common), ConfigWritable: opts.ConfigWritable}
	if err != nil {
		next.ConfigWritable = next.ConfigWritable || registry.configWritable(r.common)
	}
	if old != nil {
		next.ConfigWritable = next.ConfigWritable || old.ConfigWritable
		next.Accepted = old.Accepted
	}
	if old == nil || !old.ConfigWritable {
		now, err := baseline(ctx, r, old)
		if err != nil {
			return err
		}
		next.Accepted = now
	}
	if old != nil && old.ConfigWritable == next.ConfigWritable && slices.Equal(old.Accepted, next.Accepted) && old.store == s.dir {
		if _, err := os.Stat(old.file()); err == nil {
			return nil
		}
	}
	next.store = s.dir
	if err := writeRecord(next.file(), record{Shared: next}); err != nil {
		return err
	}
	registry.putShared(next)
	return nil
}

func newWorkspace(path string, r *repository, isolated bool) *workspace {
	ws := &workspace{Path: path, Inode: inode(path), Kind: r.kind, Top: r.top, GitDir: r.gitDir, Common: r.common, Isolated: isolated}
	if r.top != path {
		ws.Kind = kindOutside
	}
	switch ws.Kind {
	case kindDir:
		ws.GitInode = inode(r.gitDir)
	case kindLink:
		ws.Target, _ = os.Readlink(filepath.Join(path, ".git"))
		ws.GitInode = inode(r.gitDir)
	}
	return ws
}

func (ws *workspace) repository() *repository {
	return &repository{kind: ws.Kind, top: ws.Top, gitDir: ws.GitDir, common: ws.Common, bare: ws.Top == ws.GitDir}
}

// verify compares the workspace with its record. It does not follow what it
// finds.
func (ws *workspace) verify() error {
	if ws.Kind == kindNone {
		return nil
	}
	path := filepath.Join(ws.Path, ".git")
	info, err := os.Lstat(path)
	gone := errors.Is(err, fs.ErrNotExist)
	if err != nil && !gone {
		return changed(ws.Path, "its .git cannot be read", ws.file())
	}
	reason := ""
	switch ws.Kind {
	case kindOutside:
		if !gone {
			reason = "it has a .git that was not there when its task started"
		}
	case kindDir:
		switch {
		case ws.Top == ws.GitDir: // a bare repository has no .git
		case gone:
			reason = "its .git folder is gone"
		case !info.IsDir() || ws.GitInode != 0 && inode(path) != ws.GitInode:
			reason = "its .git is not the folder that was there when its task started"
		}
	case kindLink:
		target, err := os.Readlink(path)
		if err != nil || target != ws.Target || ws.GitInode != 0 && inode(ws.GitDir) != ws.GitInode {
			reason = "its .git link leads somewhere else than when its task started"
		}
	case kindFile:
		if gone {
			reason = "its .git file is gone"
			break
		}
		reason = "its .git file names another Git folder than when its task started"
		if text, err := readSmall(path); err == nil && info.Mode().IsRegular() {
			target, _ := strings.CutPrefix(text, "gitdir: ")
			if !filepath.IsAbs(target) {
				target = filepath.Join(ws.Path, target)
			}
			if realPath(target) == ws.GitDir {
				reason = ""
			}
		}
	}
	if reason == "" {
		// Git follows a commondir file wherever it finds one.
		if _, err := os.Lstat(filepath.Join(ws.Common, "commondir")); err == nil {
			reason = "its Git folder names another repository"
		} else if ws.Common != ws.GitDir {
			if common, err := commonOf(ws.GitDir); err != nil || common != ws.Common && isGitDir(ws.GitDir) {
				reason = "its Git folder names another repository"
			}
		}
	}
	if reason == "" {
		return nil
	}
	return changed(ws.Path, reason, ws.file())
}

// forgotten reports whether the person deleted the record's file to accept the
// workspace as it is, and then records it anew.
func (ws *workspace) forgotten() bool { return ws.accepted() != nil }

// accepted is the new record of a workspace whose file was deleted, nil while
// the file is there or when the workspace cannot be recorded.
func (ws *workspace) accepted() *workspace {
	if _, err := os.Stat(ws.file()); !errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	r, err := discover(ws.Path)
	if err != nil {
		return nil
	}
	next := &workspace{Path: ws.Path, Inode: inode(ws.Path), Kind: kindNone, Isolated: ws.Isolated}
	if r != nil {
		if r.firstSight(ws.Path) != nil {
			return nil
		}
		next = newWorkspace(ws.Path, r, ws.Isolated)
	}
	s := &Store{dir: ws.store}
	if next.Isolated && next.Common != "" {
		if err := s.share(context.Background(), r, Options{}, true); err != nil {
			return nil
		}
	}
	if err := s.saveWorkspace(next); err != nil {
		return nil
	}
	return registry.workspaceAt(ws.Path)
}

// repo describes the workspace for the container that gets it as dir.
func (ws *workspace) repo(ctx context.Context, dir string) (*Repo, error) {
	if ws.Common == "" {
		return &Repo{}, nil
	}
	r := &Repo{CommonDir: ws.Common, Outside: !within(ws.Common, ws.Path)}
	add := func(path string, readOnly bool) {
		// The container sees the workspace under the name it was given.
		target := path
		if rel, err := filepath.Rel(ws.Path, path); err == nil && within(path, ws.Path) {
			target = filepath.Join(dir, rel)
		}
		r.Mounts = append(r.Mounts, Mount{Source: path, Target: target, ReadOnly: readOnly})
	}
	// A mount point cannot be renamed or removed in the container, but the
	// folder above it can: .git itself has to be one.
	switch {
	case ws.Kind == kindDir && ws.Top != ws.GitDir && !r.Outside:
		add(ws.GitDir, false)
	case ws.Kind == kindFile:
		add(filepath.Join(ws.Path, ".git"), true)
	}
	// Git runs hooks from <common>/hooks and commands named in its config on
	// the host too. The hooks folder is made so the agent cannot make it.
	hooks := filepath.Join(ws.Common, "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		return nil, fmt.Errorf("protect git hooks: %w", err)
	}
	add(hooks, true)
	config := filepath.Join(ws.Common, "config")
	if info, err := os.Stat(config); err != nil || !info.Mode().IsRegular() {
		return r, nil
	}
	add(config, true)
	if !worktreeConfig(ctx, config) {
		return r, nil
	}
	// With extensions.worktreeConfig every checkout has a config file more.
	trees := filepath.Join(ws.Common, "worktrees")
	if err := os.MkdirAll(trees, 0o755); err != nil {
		return nil, fmt.Errorf("protect git config: %w", err)
	}
	add(trees, true)
	own := []string{ws.Common}
	if ws.GitDir != ws.Common {
		add(ws.GitDir, false)
		own = append(own, ws.GitDir)
	}
	for _, d := range own {
		path := filepath.Join(d, "config.worktree")
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDONLY, 0o644)
		if err != nil {
			return nil, fmt.Errorf("protect git config: %w", err)
		}
		f.Close()
		add(path, true)
	}
	return r, nil
}

func (s *Store) saveWorkspace(ws *workspace) error {
	next := *ws
	next.store = s.dir
	if old := registry.workspaceAt(ws.Path); old != nil && *old == next {
		if _, err := os.Stat(next.file()); err == nil {
			return nil
		}
	}
	if err := writeRecord(next.file(), record{Workspace: &next}); err != nil {
		return err
	}
	registry.putWorkspace(&next)
	return nil
}

func (ws *workspace) file() string { return recordFile(ws.store, "workspace", ws.Path) }
func (c *shared) file() string     { return recordFile(c.store, "repository", c.Path) }

func recordFile(dir, kind, path string) string {
	sum := sha256.Sum256([]byte(path))
	return filepath.Join(dir, kind+"-"+hex.EncodeToString(sum[:8])+".json")
}

func writeRecord(path string, rec record) error {
	b, err := json.MarshalIndent(rec, "", "  ")
	if err == nil {
		err = writeFile(path, append(b, '\n'), 0o600)
	}
	if err != nil {
		return fmt.Errorf("git guard: %w", err)
	}
	return nil
}

// files is held while a file is written, so that Forget does not remove the
// folder under it.
var files sync.Mutex

// writeFile replaces path as a whole, making its folder.
func writeFile(path string, data []byte, mode os.FileMode) error {
	files.Lock()
	defer files.Unlock()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	err = errors.Join(err, tmp.Chmod(mode), tmp.Close())
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (r *records) empty() bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.workspaces) == 0 && len(r.shared) == 0
}

func (r *records) putWorkspace(ws *workspace) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.workspaces[ws.Path] = ws
}

func (r *records) dropWorkspace(path string) *workspace {
	r.mu.Lock()
	defer r.mu.Unlock()
	ws := r.workspaces[path]
	delete(r.workspaces, path)
	return ws
}

// dropShared drops the record of the shared Git folder path once it is gone.
func (r *records) dropShared(path string) *shared {
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.shared[path]
	delete(r.shared, path)
	return c
}

func (r *records) putShared(c *shared) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.shared[c.Path] = c
}

// workspaceAt is the record of the folder path itself, nil when it has none or
// the folder was replaced.
func (r *records) workspaceAt(path string) *workspace {
	r.mu.RLock()
	ws := r.workspaces[path]
	r.mu.RUnlock()
	if ws == nil || !same(ws.Path, ws.Inode) {
		return nil
	}
	return ws
}

// workspaceOf is the record of the nearest workspace that holds path.
func (r *records) workspaceOf(path string) *workspace {
	for d := path; ; d = filepath.Dir(d) {
		if ws := r.workspaceAt(d); ws != nil {
			return ws
		}
		if filepath.Dir(d) == d {
			return nil
		}
	}
}

// lexical is the isolated workspace that path, as it is written, goes
// through, wherever a link in it leads.
func (r *records) lexical(path string) *workspace {
	for d := path; ; d = filepath.Dir(d) {
		if real, err := filepath.EvalSymlinks(d); err == nil {
			if ws := r.workspaceAt(real); ws != nil && ws.Isolated {
				return ws
			}
		}
		if filepath.Dir(d) == d {
			return nil
		}
	}
}

// sharedAt is the record of the shared Git folder path, nil when it has none
// or the folder was replaced.
func (r *records) sharedAt(path string) *shared {
	r.mu.RLock()
	c := r.shared[path]
	r.mu.RUnlock()
	if c == nil || !same(c.Path, c.Inode) {
		return nil
	}
	return c
}

// configWritable is what the record of the Git folder path says, also when
// another folder is there now.
func (r *records) configWritable(path string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	c := r.shared[path]
	return c != nil && c.ConfigWritable
}

// sharedNow is sharedAt for a decision about trust: a folder that an agent can
// have put in the place of the recorded one is an error, not one without a
// record. The agent may put the recorded one back at any moment.
func (r *records) sharedNow(path string) (*shared, error) {
	if c := r.sharedAt(path); c != nil {
		return c, nil
	}
	r.mu.RLock()
	c := r.shared[path]
	r.mu.RUnlock()
	if c != nil && r.agentWrites(filepath.Dir(path)) {
		return nil, changed(path, "it is not the folder that was there when its task started", c.file())
	}
	return nil, nil
}

// agentWrites reports whether an isolated agent can write at path: in a
// workspace, or in a Git folder it shares.
func (r *records) agentWrites(path string) bool {
	for d := path; ; d = filepath.Dir(d) {
		if ws := r.workspaceAt(d); ws != nil && ws.Isolated || r.sharedAt(d) != nil {
			return true
		}
		if filepath.Dir(d) == d {
			return false
		}
	}
}

// inOtherWorkspace reports whether the Git folder common lies in an isolated
// workspace that is not its own checkout, so that no mount protects it.
func (r *records) inOtherWorkspace(common string) bool {
	for d := filepath.Dir(common); ; d = filepath.Dir(d) {
		if ws := r.workspaceAt(d); ws != nil && ws.Isolated && ws.Common != common {
			return true
		}
		if filepath.Dir(d) == d {
			return false
		}
	}
}

// storeFor is the folder of the records that r is pinned by.
func (r *records) storeFor(repo *repository) string {
	if c := r.sharedAt(repo.common); c != nil {
		return c.store
	}
	for d := repo.gitDir; ; d = filepath.Dir(d) {
		if ws := r.workspaceAt(d); ws != nil {
			return ws.store
		}
		if c := r.sharedAt(d); c != nil {
			return c.store
		}
		if filepath.Dir(d) == d {
			return ""
		}
	}
}

// guardedCommon is the recorded shared Git folder that r belongs to. It goes
// by where r's own Git folder lies, not by what that folder says.
func guardedCommon(r *repository) (string, bool) {
	if main := mainOf(r.gitDir); main != "" && registry.sharedAt(main) != nil {
		return main, true
	}
	return r.gitDir, registry.sharedAt(r.gitDir) != nil
}
