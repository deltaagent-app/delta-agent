package gitguard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/childproc"
)

// A task in the sandbox gets a Git folder of its own instead of the
// repository's: its own refs, index and config, with the repository's objects
// readable next to its own. Only the task's branch, the branch it is merged
// into and those of its subtasks (subtaskrefs.go) are in it. What the agent does there reaches the repository in
// one way: Take brings the commits of the task's branch over (taketask.go).
//
// The host never runs Git in that folder. It writes files there through
// os.Root, which no link in the folder leads out of, and reads object files
// and branch names, nothing else.
//
// <data dir>/git-tasks/<key>/
//
//	state.json  what the host knows; the agent does not see this folder
//	dotgit      the .git file of a linked worktree, naming git/
//	none        an empty file, put over the alternates of borrowed objects
//	git/        the Git folder the agent writes in

// TasksFolder is the name of the folder of the tasks' Git folders, next to a
// store's own folder.
const TasksFolder = "git-tasks"

// refs the host keeps in the repository for a task.
const (
	// holdRefs keep the objects a task borrows from being pruned.
	holdRefs = "refs/delta-agent/tasks/"
	// keptRefs hold commits that were not put on the task's branch.
	keptRefs = "refs/delta-agent/kept/"
	// incomingRefs exist while commits are taken.
	incomingRefs = "refs/delta-agent/incoming/"
)

// taskGitTimeout bounds one git command on the host for a task's folder.
const taskGitTimeout = 2 * time.Minute

// isolateTimeout bounds describing a repository for a container.
const isolateTimeout = 30 * time.Second

var taskKeyRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,99}$`)

// ErrUnsupported means a task cannot get a Git folder of its own for this
// repository, or not in the state it is in.
var ErrUnsupported = errors.New("the sandbox cannot give this task a Git folder of its own")

func unsupported(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrUnsupported, fmt.Sprintf(format, args...))
}

// TaskSpec names a task's Git folder.
type TaskSpec struct {
	// Key names the folder: the task's id.
	Key string
	// Dir is the workspace.
	Dir string
	// Target is the branch the task's work is merged into, "" when unknown.
	Target string
	// View asks for the folder as it is and read-only (TaskView).
	View bool
}

// taskState is what the host knows of a task's Git folder.
type taskState struct {
	Key string `json:"key"`
	// Workspace is the workspace with its links resolved, Top the folder
	// that holds its .git.
	Workspace string `json:"workspace"`
	Top       string `json:"top"`
	GitDir    string `json:"git_dir"`
	Common    string `json:"common_dir"`
	// Branch is the task's branch as a full ref, "" for a detached HEAD.
	Branch string `json:"branch,omitempty"`
	Target string `json:"target,omitempty"`
	// Given is the commit both sides had last: what the agent's branch was
	// set to, or what was taken from it.
	Given string `json:"given,omitempty"`
	// Seen sums up the branches on both sides when commits were last taken.
	Seen string `json:"seen,omitempty"`
	// Aside are the commits that were kept apart then.
	Aside []Aside `json:"aside,omitempty"`
	// Subtasks are the subtasks' branches the folder was offered, each with
	// its commit, and Held the commits kept for them (subtaskrefs.go).
	Subtasks map[string]string `json:"subtasks,omitempty"`
	Held     []string          `json:"held,omitempty"`
}

// Aside is a commit of the agent that is not on the task's branch in the
// repository.
type Aside struct {
	Commit string `json:"commit"`
	// Ref holds it in the repository. Who deletes the ref drops the commit.
	Ref string `json:"ref"`
	// Reason is one of the Aside words, Branch what the agent had checked
	// out for AsideElsewhere ("" for no branch).
	Reason string `json:"reason"`
	Branch string `json:"branch,omitempty"`
}

// Why a commit was kept apart.
const (
	// AsideRewritten: the task's branch no longer holds what it held here.
	AsideRewritten = "rewritten"
	// AsideDiverged: the branch got other commits here in the meantime.
	AsideDiverged = "diverged"
	// AsideElsewhere: the agent had another branch or a commit checked out.
	AsideElsewhere = "elsewhere"
	// AsideInUse: the branch is checked out in another folder by now.
	AsideInUse = "in_use"
)

// taskFolders are the folders of the stores that were opened.
var taskFolders sync.Map

// inTaskFolder reports whether dir is in a task's Git folder: no git of the
// host runs there.
func inTaskFolder(dir string) bool {
	dir, found := realPath(dir), false
	taskFolders.Range(func(root, _ any) bool {
		found = within(dir, root.(string))
		return !found
	})
	return found
}

var taskLocks sync.Map // the path of a task's folder to its *sync.Mutex

func (s *Store) lockTask(key string) func() {
	v, _ := taskLocks.LoadOrStore(s.taskDir(key), &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

func (s *Store) tasksDir() string          { return filepath.Join(filepath.Dir(s.dir), TasksFolder) }
func (s *Store) taskDir(key string) string { return filepath.Join(s.tasksDir(), key) }

// Tasks are the keys of the Git folders there are.
func (s *Store) Tasks() []string {
	if s == nil {
		return nil
	}
	entries, _ := os.ReadDir(s.tasksDir())
	var out []string
	for _, e := range entries {
		if e.IsDir() && taskKeyRE.MatchString(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out
}

// HasTask reports whether the task key has a Git folder.
func (s *Store) HasTask(key string) bool {
	if s == nil || !taskKeyRE.MatchString(key) {
		return false
	}
	_, err := os.Lstat(s.taskDir(key))
	return err == nil
}

// TaskIn reports whether a task with a Git folder of its own works in dir.
// Whatever else runs there on the agent's files then gets the repository
// read-only. A folder that cannot be read counts.
func (s *Store) TaskIn(dir string) bool {
	real := realPath(dir)
	for _, key := range s.Tasks() {
		if st, err := s.readTask(key); err != nil || st != nil && st.Workspace == real {
			return true
		}
	}
	return false
}

// readTask is the state of a task's folder, nil when it has none.
func (s *Store) readTask(key string) (*taskState, error) {
	b, err := os.ReadFile(filepath.Join(s.taskDir(key), "state.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	st := &taskState{}
	if err == nil {
		err = json.Unmarshal(b, st)
	}
	if err != nil {
		return nil, fmt.Errorf("git guard: the Git folder of task %s: %w", key, err)
	}
	return st, nil
}

func (s *Store) writeTask(st *taskState) error {
	b, err := json.MarshalIndent(st, "", "  ")
	if err == nil {
		err = writeFile(filepath.Join(s.taskDir(st.Key), "state.json"), append(b, '\n'), 0o600)
	}
	if err != nil {
		return fmt.Errorf("git guard: %w", err)
	}
	return nil
}

// TaskRepo is Isolate for a task that gets a Git folder of its own: it makes
// the folder, or brings the one the task has up to date, and describes it for
// the container. Commits the agent left in it are taken first. The Repo of a
// workspace without a repository is empty.
func (s *Store) TaskRepo(ctx context.Context, spec TaskSpec) (*Repo, error) {
	if s == nil {
		return nil, errors.New("git guard: no store")
	}
	if !taskKeyRE.MatchString(spec.Key) {
		return nil, fmt.Errorf("git guard: %q cannot name a Git folder", spec.Key)
	}
	ws, err := s.isolate(ctx, spec.Dir, Options{})
	if err != nil {
		return nil, err
	}
	defer s.lockTask(spec.Key)()
	if ws == nil || ws.Common == "" {
		return &Repo{}, nil
	}
	old, err := s.readTask(spec.Key)
	if err != nil {
		return nil, err
	}
	if old != nil {
		if _, err := s.take(ctx, old); err != nil {
			return nil, fmt.Errorf("the commits this task made before cannot be taken over: %w. "+
				"Delete %s to start without them", err, s.taskDir(spec.Key))
		}
	}
	r := ws.repository()
	settings, stores, err := borrowable(ctx, ws, r)
	if err != nil {
		return nil, err
	}
	st := &taskState{Key: spec.Key, Workspace: ws.Path, Top: ws.Top, GitDir: ws.GitDir, Common: ws.Common}
	if st.Branch, err = symbolicHead(ctx, ws.Path); err != nil {
		return nil, err
	}
	if st.Target, err = targetRef(ctx, ws.Path, spec.Target); err != nil {
		return nil, err
	}
	if st.Target == st.Branch {
		st.Target = ""
	}
	if old != nil && old.Common == st.Common {
		st.Subtasks, st.Held = old.Subtasks, old.Held
	}
	same := old != nil && old.Workspace == st.Workspace && old.Common == st.Common && old.Branch == st.Branch
	if same {
		st.Given, st.Seen, st.Aside = old.Given, old.Seen, old.Aside
		if same, err = s.forward(ctx, st); err != nil {
			return nil, err
		}
	}
	if !same {
		if err := s.build(ctx, st, settings); err != nil {
			return nil, err
		}
	}
	if err := s.hold(ctx, st); err != nil {
		return nil, err
	}
	if err := s.writeTask(st); err != nil {
		return nil, err
	}
	return s.taskMounts(ws, spec, stores, settings)
}

// Mounts is what a container with the workspace dir gets: TaskRepo for a task
// with a key, else Isolate.
func (s *Store) Mounts(ctx context.Context, dir string, task TaskSpec) (*Repo, error) {
	if task.Key != "" {
		task.Dir = dir
		if task.View {
			return s.TaskView(ctx, task)
		}
		return s.TaskRepo(ctx, task)
	}
	ctx, cancel := context.WithTimeout(ctx, isolateTimeout)
	defer cancel()
	return s.Isolate(ctx, dir, Options{})
}

// Offer brings a task's Git folder up to what the repository has: commits a
// person or a merge put on the task's branch, and the newest commit of its
// target. The agent must not be at work. Commits of its own are never lost
// by it: a branch that holds any stays as it is.
func (s *Store) Offer(ctx context.Context, key string) error {
	if !s.HasTask(key) {
		return nil
	}
	defer s.lockTask(key)()
	st, err := s.readTask(key)
	if err != nil || st == nil {
		return err
	}
	if _, err := s.take(ctx, st); err != nil {
		return err
	}
	if branch, err := symbolicHead(ctx, st.dir()); err != nil || branch != st.Branch {
		return err // another branch is checked out here: the next start sees to it
	}
	if _, err := s.forward(ctx, st); err != nil {
		return err
	}
	if err := s.hold(ctx, st); err != nil {
		return err
	}
	return s.writeTask(st)
}

// borrowable reads what the folder is made from and refuses a repository, or
// a state of one, that it cannot be made for.
func borrowable(ctx context.Context, ws *workspace, r *repository) ([]setting, []string, error) {
	if r.bare {
		return nil, nil, unsupported("%s is a bare repository, without files to work on. Use a checkout of it", ws.Path)
	}
	for name, what := range map[string]string{
		"MERGE_HEAD": "a merge", "CHERRY_PICK_HEAD": "a cherry-pick", "REVERT_HEAD": "a revert",
		"rebase-merge": "a rebase", "rebase-apply": "a rebase",
	} {
		if _, err := os.Lstat(filepath.Join(r.gitDir, name)); err == nil {
			return nil, nil, unsupported("%s is not finished in %s. Finish or abort it first", what, ws.Path)
		}
	}
	settings, err := repositoryConfig(ctx, ws.Path)
	if err != nil {
		return nil, nil, err
	}
	for _, set := range settings {
		if set.key == "extensions.partialclone" || strings.HasPrefix(set.key, "remote.") && strings.HasSuffix(set.key, ".promisor") && set.value != "false" {
			return nil, nil, unsupported("%s is a partial clone, which fetches missing files while Git works. "+
				"Fetch them all first: git fetch --refetch --no-filter, then unset %s", ws.Path, set.key)
		}
	}
	stores, err := objectStores(filepath.Join(ws.Common, "objects"))
	return settings, stores, err
}

// objectStores are the object folder path and those it borrows from, as Git
// finds them.
func objectStores(path string) ([]string, error) {
	out := []string{realPath(path)}
	for i := 0; i < len(out); i++ {
		if len(out) > 16 {
			return nil, unsupported("%s borrows objects from too many repositories", path)
		}
		text, err := readSmall(filepath.Join(out[i], "info", "alternates"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, line := range strings.Split(text, "\n") {
			if line == "" || line[0] == '#' {
				continue
			}
			if line[0] == '"' {
				if line, err = strconv.Unquote(line); err != nil {
					return nil, unsupported("%s names a folder that cannot be read", filepath.Join(out[i], "info", "alternates"))
				}
			}
			if !filepath.IsAbs(line) {
				line = filepath.Join(out[i], line)
			}
			next := realPath(line)
			if _, err := os.Stat(next); errors.Is(err, fs.ErrNotExist) || slices.Contains(out, next) {
				continue // Git goes on without it
			}
			// The agent gets to read it, so it has to be what it says.
			if filepath.Base(next) != "objects" || !isGitDir(filepath.Dir(next)) {
				return nil, unsupported("the repository borrows objects from %s, which is not in a Git folder", next)
			}
			out = append(out, next)
		}
	}
	for _, p := range out {
		if strings.ContainsAny(p, "\n\r\"") {
			return nil, unsupported("the path %q has a quote or a line break", p)
		}
	}
	return out, nil
}

// build makes the folder anew from what the repository has.
func (s *Store) build(ctx context.Context, st *taskState, settings []setting) error {
	dir := s.taskDir(st.Key)
	if err := removeTree(filepath.Join(dir, "git")); err != nil {
		return fmt.Errorf("git guard: %w", err)
	}
	for _, d := range []string{"objects/info", "objects/pack", "refs/heads", "refs/tags", "info", "hooks"} {
		if err := os.MkdirAll(filepath.Join(dir, "git", filepath.FromSlash(d)), 0o755); err != nil {
			return fmt.Errorf("git guard: %w", err)
		}
	}
	root, err := os.OpenRoot(filepath.Join(dir, "git"))
	if err != nil {
		return fmt.Errorf("git guard: %w", err)
	}
	defer root.Close()
	tip, err := commitOf(ctx, st.dir(), st.tipRev())
	if err != nil {
		return err
	}
	head := tip
	if st.Branch != "" {
		head = "ref: " + st.Branch
		if tip != "" {
			if err := putFile(root, st.Branch, []byte(tip+"\n")); err != nil {
				return err
			}
		}
	}
	if err := errors.Join(
		putFile(root, "HEAD", []byte(head+"\n")),
		putFile(root, "config", taskConfig(settings, st)),
		copyInto(root, "shallow", filepath.Join(st.Common, "shallow")),
		copyInto(root, "info/exclude", filepath.Join(st.Common, "info", "exclude")),
		copyInto(root, "info/attributes", filepath.Join(st.Common, "info", "attributes")),
		copyInto(root, "info/sparse-checkout", filepath.Join(st.GitDir, "info", "sparse-checkout")),
		copyIndex(root, st.GitDir),
	); err != nil {
		return err
	}
	st.Given, st.Aside = tip, nil
	if err := offerTarget(ctx, root, st); err != nil {
		return err
	}
	refs, err := readTaskRefs(root, st)
	if err != nil {
		return err
	}
	st.Seen = refs.sum() + " " + tip
	return nil
}

// forward moves the folder's branch to the repository's when the agent's own
// work is all in there, or was dropped by a person. It reports false when the
// folder has to be made anew. Callers have taken the commits before.
func (s *Store) forward(ctx context.Context, st *taskState) (bool, error) {
	root, err := os.OpenRoot(filepath.Join(s.taskDir(st.Key), "git"))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("git guard: %w", err)
	}
	defer root.Close()
	refs, err := readTaskRefs(root, st)
	if err != nil {
		return false, err
	}
	if err := offerTarget(ctx, root, st); err != nil {
		return false, err
	}
	tip, err := commitOf(ctx, st.dir(), st.tipRev())
	if err != nil {
		return false, err
	}
	if tip == refs.own || tip == "" || refs.head != refs.own || !refs.onBranch {
		return refs.own != "" || tip == "", nil
	}
	if refs.own != st.Given {
		left, err := waiting(ctx, st.dir(), st.Aside)
		if err != nil || len(left) > 0 {
			return true, err // a person has still to decide
		}
	}
	// The index goes first, under Git's own lock.
	lock, err := root.OpenFile("index.lock", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return true, nil // the agent's Git is at work; the next turn has it
	}
	data, err := os.ReadFile(filepath.Join(st.GitDir, "index"))
	if err == nil {
		_, err = lock.Write(data)
	}
	err = errors.Join(err, lock.Close())
	if err == nil {
		name := st.Branch
		if name == "" {
			name = "HEAD"
		}
		err = putFile(root, name, []byte(tip+"\n"))
	}
	if err == nil {
		err = root.Rename("index.lock", "index")
	}
	if err != nil {
		_ = root.Remove("index.lock")
		return false, fmt.Errorf("git guard: update the task's Git folder: %w", err)
	}
	if refs, err = readTaskRefs(root, st); err != nil {
		return false, err
	}
	st.Given, st.Seen, st.Aside = tip, refs.sum()+" "+tip, nil
	return true, nil
}

// offerTarget writes the target branch's newest commit.
func offerTarget(ctx context.Context, root *os.Root, st *taskState) error {
	if st.Target == "" {
		return nil
	}
	tip, err := commitOf(ctx, st.dir(), st.Target)
	if err != nil || tip == "" {
		return err
	}
	if text, _ := readRooted(root, "HEAD", gitFileLimit); text == "ref: "+st.Target {
		return nil // it would move under the agent's files
	}
	return putFile(root, st.Target, []byte(tip+"\n"))
}

// hold keeps the objects the folder borrows: of its branch, its target and
// its index.
func (s *Store) hold(ctx context.Context, st *taskState) error {
	for name, rev := range map[string]string{"branch": st.tipRev(), "target": st.Target} {
		if rev == "" {
			continue
		}
		commit, err := commitOf(ctx, st.dir(), rev)
		if err != nil {
			return err
		}
		if commit == "" {
			continue
		}
		if _, err := hostGit(ctx, st.dir(), nil, "update-ref", holdRefs+st.Key+"/"+name, commit); err != nil {
			return err
		}
	}
	tree, err := hostGit(ctx, st.dir(), nil, "write-tree")
	if err != nil {
		var failed *exitError
		if errors.As(err, &failed) {
			return unsupported("%s has conflicts that are not resolved. Resolve them first", st.Workspace)
		}
		return err
	}
	_, err = hostGit(ctx, st.dir(), nil, "update-ref", holdRefs+st.Key+"/index", tree)
	return err
}

// taskMounts describes the folder for the container that gets the workspace
// as spec.Dir.
func (s *Store) taskMounts(ws *workspace, spec TaskSpec, stores []string, settings []setting) (*Repo, error) {
	dir := s.taskDir(spec.Key)
	own := filepath.Join(dir, "git")
	at := own
	out := &Repo{}
	add := func(source, target string, readOnly bool) {
		out.Mounts = append(out.Mounts, Mount{Source: source, Target: target, ReadOnly: readOnly})
	}
	if ws.Kind == kindFile {
		// The workspace's .git file names the repository; here it names the
		// task's folder.
		file := filepath.Join(dir, "dotgit")
		if err := writeFile(file, []byte("gitdir: "+own+"\n"), 0o644); err != nil {
			return nil, fmt.Errorf("git guard: %w", err)
		}
		add(own, own, false)
		add(file, filepath.Join(spec.Dir, ".git"), true)
	} else {
		// The folder covers the repository's own, which the agent never sees.
		at = ws.GitDir
		if rel, err := filepath.Rel(ws.Path, at); err == nil && within(at, ws.Path) {
			at = filepath.Join(spec.Dir, rel)
		}
		add(own, at, false)
	}
	empty := filepath.Join(dir, "none")
	if err := writeFile(empty, nil, 0o644); err != nil {
		return nil, fmt.Errorf("git guard: %w", err)
	}
	root, err := os.OpenRoot(own)
	if err != nil {
		return nil, fmt.Errorf("git guard: %w", err)
	}
	defer root.Close()
	// Every folder mounted into the task's has to be there.
	put := func(source, name string) error {
		if info, err := os.Stat(source); err != nil || !info.IsDir() {
			return nil
		}
		// The agent can have put anything there; a link is not followed.
		for i := range len(name) + 1 {
			if i < len(name) && name[i] != '/' {
				continue
			}
			if info, err := root.Lstat(name[:i]); err == nil && !info.IsDir() {
				if err := root.Remove(name[:i]); err != nil {
					return fmt.Errorf("git guard: %w", err)
				}
			}
		}
		if err := root.MkdirAll(name, 0o755); err != nil {
			return fmt.Errorf("git guard: %w", err)
		}
		add(realPath(source), filepath.Join(at, filepath.FromSlash(name)), true)
		return nil
	}
	if err := put(filepath.Join(ws.Common, "hooks"), "hooks"); err != nil {
		return nil, err
	}
	var alternates bytes.Buffer
	for i, store := range stores {
		name := "borrowed/" + strconv.Itoa(i)
		if err := put(store, name+"/objects"); err != nil {
			return nil, err
		}
		inside := filepath.Join(at, "borrowed", strconv.Itoa(i), "objects")
		fmt.Fprintln(&alternates, inside)
		if _, err := os.Lstat(filepath.Join(store, "info", "alternates")); err == nil {
			// Those are in the list themselves; their paths are not there.
			add(empty, filepath.Join(inside, "info", "alternates"), true)
		}
		// Git LFS looks for files next to borrowed objects.
		lfs := filepath.Join(filepath.Dir(store), "lfs", "objects")
		if i == 0 {
			lfs = lfsObjects(ws.Common, settings)
		}
		if err := put(lfs, name+"/lfs/objects"); err != nil {
			return nil, err
		}
	}
	if err := putFile(root, "objects/info/alternates", alternates.Bytes()); err != nil {
		return nil, err
	}
	// The repositories of submodules can be read, not written. A linked
	// worktree's .git files name them where they are.
	modules := filepath.Join(ws.GitDir, "modules")
	if ws.Kind != kindFile {
		return out, put(modules, "modules")
	}
	if info, err := os.Stat(modules); err == nil && info.IsDir() {
		add(modules, modules, true)
	}
	return out, nil
}

// dir is where the host's git runs for the task: the workspace, or the
// repository once that is gone.
func (st *taskState) dir() string {
	if ws := registry.workspaceAt(st.Workspace); ws != nil && ws.Common == st.Common {
		return st.Workspace
	}
	return st.Common
}

// tipRev is what names the task's branch in the repository.
func (st *taskState) tipRev() string {
	if st.Branch == "" {
		return "HEAD"
	}
	return st.Branch
}

// exitError is a git command that ran and failed.
type exitError struct {
	args   []string
	stderr string
	err    error
}

func (e *exitError) Error() string {
	msg := strings.TrimSpace(e.stderr)
	if len(msg) > 600 {
		msg = msg[:600] + "…"
	}
	return fmt.Sprintf("git %s: %v: %s", e.args[0], e.err, msg)
}

func (e *exitError) Unwrap() error { return e.err }

// hostGit runs git on the repository that holds dir, never on a task's folder.
func hostGit(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, taskGitTimeout)
	defer cancel()
	cmd, err := Command(ctx, dir, args...)
	if err != nil {
		return "", err
	}
	cmd.Env = append(append(cmd.Environ(), "LC_ALL=C", "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1"), env...)
	var out, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := childproc.Run(cmd); err != nil {
		if ctx.Err() != nil {
			return "", fmt.Errorf("git %s: %w", args[0], ctx.Err())
		}
		return "", &exitError{args: args, stderr: stderr.String(), err: err}
	}
	return strings.TrimSpace(out.String()), nil
}

// commitOf is the commit rev names in the repository, "" when there is none.
func commitOf(ctx context.Context, dir, rev string) (string, error) {
	out, err := hostGit(ctx, dir, nil, "rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{commit}")
	var failed *exitError
	if errors.As(err, &failed) && strings.TrimSpace(failed.stderr) == "" {
		return "", nil
	}
	return out, err
}

func symbolicHead(ctx context.Context, dir string) (string, error) {
	out, err := hostGit(ctx, dir, nil, "symbolic-ref", "--quiet", "HEAD")
	var failed *exitError
	if errors.As(err, &failed) && strings.TrimSpace(failed.stderr) == "" {
		return "", nil
	}
	return out, err
}

// targetRef is the full name of the branch name: one here, else a remote's.
func targetRef(ctx context.Context, dir, name string) (string, error) {
	if name == "" {
		return "", nil
	}
	for _, ref := range []string{"refs/heads/" + name, "refs/remotes/" + name} {
		if commit, err := commitOf(ctx, dir, ref); err != nil || commit != "" {
			return ref, err
		}
	}
	return "", nil
}

// isAncestor reports whether old is in the history of next. A commit the
// repository does not have is not.
func isAncestor(ctx context.Context, dir, old, next string) (bool, error) {
	if old == "" || old == next {
		return true, nil
	}
	for _, c := range []string{old, next} {
		if have, err := commitOf(ctx, dir, c); err != nil || have == "" {
			return false, err
		}
	}
	_, err := hostGit(ctx, dir, nil, "merge-base", "--is-ancestor", old, next)
	var failed *exitError
	if errors.As(err, &failed) && strings.TrimSpace(failed.stderr) == "" {
		return false, nil
	}
	return err == nil, err
}

// putFile replaces a file of the task's folder as a whole.
func putFile(root *os.Root, name string, data []byte) error {
	name = filepath.FromSlash(name)
	if err := root.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		return fmt.Errorf("git guard: %w", err)
	}
	tmp := name + ".delta-agent"
	_ = root.RemoveAll(tmp)
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("git guard: %w", err)
	}
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err == nil {
		err = root.Rename(tmp, name)
	}
	if err != nil {
		_ = root.Remove(tmp)
		return fmt.Errorf("git guard: %w", err)
	}
	return nil
}

// copyInto copies a file of the repository, if it is there.
func copyInto(root *os.Root, name, from string) error {
	data, err := os.ReadFile(from)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("git guard: %w", err)
	}
	return putFile(root, name, data)
}

// copyIndex copies the checkout's index, so that the agent sees the same
// state and Git need not read every file again.
func copyIndex(root *os.Root, gitDir string) error {
	shared, _ := filepath.Glob(filepath.Join(gitDir, "sharedindex.*"))
	for _, p := range shared {
		if err := copyInto(root, filepath.Base(p), p); err != nil {
			return err
		}
	}
	return copyInto(root, "index", filepath.Join(gitDir, "index"))
}

// removeTree removes a folder an agent wrote in, which can hold folders
// nobody may enter.
func removeTree(path string) error {
	err := os.RemoveAll(path)
	if err == nil {
		return nil
	}
	root, openErr := os.OpenRoot(path)
	if openErr != nil {
		return err
	}
	var open func(name string)
	open = func(name string) {
		if info, err := root.Lstat(name); err != nil || !info.IsDir() || root.Chmod(name, 0o700) != nil {
			return
		}
		f, err := root.Open(name)
		if err != nil {
			return
		}
		entries, _ := f.ReadDir(-1)
		f.Close()
		for _, e := range entries {
			if e.IsDir() {
				open(filepath.Join(name, e.Name()))
			}
		}
	}
	open(".")
	root.Close()
	return os.RemoveAll(path)
}
