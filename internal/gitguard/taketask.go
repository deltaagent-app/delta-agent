package gitguard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Taking the commits of a task's own Git folder into the repository.
//
// The folder is the agent's, so Git never runs in it. Its branch is read as a
// file, and its object files are copied into a repository the host makes for
// the occasion (the reader): nothing else of the folder comes along, and what
// was copied cannot change any more. The repository then fetches from the
// reader, which checks every object.

const (
	// maxTakeBytes bounds the new objects of one take.
	maxTakeBytes = 8 << 30
	// maxTaskRefs bounds the branches read from a task's folder.
	maxTaskRefs = 200
	// maxPackedRefs bounds reading its packed-refs file.
	maxPackedRefs = 4 << 20
	// indexWait is how long another git may hold the checkout's index.
	indexWait = 5 * time.Second
)

// Taken is what Take did, and what it left.
type Taken struct {
	// Branch is the task's branch, "" for a detached HEAD. From and To are
	// its commits in the repository before and after, the same when there was
	// nothing to take; Commits counts the new ones.
	Branch   string `json:"branch,omitempty"`
	From     string `json:"from,omitempty"`
	To       string `json:"to,omitempty"`
	Commits  int    `json:"commits,omitempty"`
	LFSFiles int    `json:"lfs_files,omitempty"`
	// Aside are commits that are not on the branch and wait for a person;
	// New says that one of them was not there the last time.
	Aside []Aside `json:"aside,omitempty"`
	New   bool    `json:"new,omitempty"`
	// Others are branches the agent made besides, which stay in its folder
	// and go with it.
	Others []string `json:"others,omitempty"`
}

// Changed reports whether there is something to tell a person.
func (t *Taken) Changed() bool { return t != nil && (t.From != t.To || t.New) }

// Take brings the commits of a task's branch from its own Git folder into the
// repository: only those of that branch, and only when they follow on what the
// branch holds there. Others are kept under a ref of their own (Taken.Aside),
// and the branch stays. Without a folder there is nothing to take.
func (s *Store) Take(ctx context.Context, key string) (*Taken, error) {
	if !s.HasTask(key) {
		return &Taken{}, nil
	}
	defer s.lockTask(key)()
	st, err := s.readTask(key)
	if err != nil || st == nil {
		return &Taken{}, err
	}
	return s.take(ctx, st)
}

// Release takes what is left and removes the task's folder with the refs that
// kept its objects. Commits that were kept apart stay in the repository. When
// taking fails the folder stays too, unless force says that it may go.
func (s *Store) Release(ctx context.Context, key string, force bool) (*Taken, error) {
	if !s.HasTask(key) {
		return &Taken{}, nil
	}
	defer s.lockTask(key)()
	taken := &Taken{}
	st, err := s.readTask(key)
	if err != nil && !force {
		return taken, err
	}
	if st != nil && isGitDir(st.Common) {
		if taken, err = s.take(ctx, st); err != nil && !force {
			return taken, err
		}
		for _, name := range st.holds() {
			if _, err := hostGit(ctx, st.dir(), nil, "update-ref", "-d", holdRefs+key+"/"+name); err != nil && !force {
				return taken, err
			}
		}
	}
	if err := removeTree(s.taskDir(key)); err != nil {
		return taken, fmt.Errorf("git guard: %w", err)
	}
	_ = os.Remove(s.tasksDir()) // only when it is empty
	return taken, nil
}

// take is Take for a locked task.
func (s *Store) take(ctx context.Context, st *taskState) (*Taken, error) {
	root, err := os.OpenRoot(filepath.Join(s.taskDir(st.Key), "git"))
	if errors.Is(err, fs.ErrNotExist) {
		return &Taken{Branch: shortRef(st.Branch)}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("git guard: %w", err)
	}
	defer root.Close()
	refs, err := readTaskRefs(root, st)
	if err != nil {
		return nil, err
	}
	dir := st.dir()
	onBranch := true
	if st.Branch == "" {
		// The commits belong to the detached HEAD they were made on.
		now, err := symbolicHead(ctx, dir)
		if err != nil {
			return nil, err
		}
		onBranch = now == ""
	}
	tip, err := commitOf(ctx, dir, st.tipRev())
	if err != nil {
		return nil, err
	}
	out := &Taken{Branch: shortRef(st.Branch), From: tip, To: tip, Others: refs.others}
	if seen := refs.sum() + " " + tip; seen == st.Seen {
		out.Aside, err = waiting(ctx, dir, st.Aside)
		return out, err
	}
	var wanted []string
	for _, c := range []string{refs.own, refs.head} {
		if c == "" || c == tip || c == st.Given || slices.Contains(wanted, c) {
			continue
		}
		if have, err := isAncestor(ctx, dir, c, tip); err != nil {
			return nil, err
		} else if !have {
			wanted = append(wanted, c)
		}
	}
	if len(wanted) > 0 {
		done, err := s.fetch(ctx, st, root, wanted)
		if err != nil {
			return nil, err
		}
		defer done()
		if out.LFSFiles, err = takeLFS(ctx, root, dir, st.Common); err != nil {
			return nil, err
		}
	}
	var aside []Aside
	settled := refs.own != ""
	if refs.own != "" && refs.own != tip && refs.own != st.Given {
		reason, err := s.whyNot(ctx, st, refs.own, tip, onBranch)
		if err != nil {
			return nil, err
		}
		switch reason {
		case "behind":
		case "":
			if out.Commits, err = countNew(ctx, dir, tip, refs.own); err != nil {
				return nil, err
			}
			if err := moveBranch(ctx, st, tip, refs.own); err != nil {
				return nil, err
			}
			out.To = refs.own
		default:
			aside, settled = append(aside, Aside{Commit: refs.own, Reason: reason}), false
		}
	}
	if refs.head != "" && refs.head != refs.own {
		known, err := ofSubtask(ctx, dir, st, refs.head)
		if err != nil {
			return nil, err
		}
		for _, c := range []string{out.To, refs.own} {
			if c == "" {
				continue
			}
			have, err := isAncestor(ctx, dir, refs.head, c)
			if err != nil {
				return nil, err
			}
			known = known || have
		}
		if !known {
			aside = append(aside, Aside{Commit: refs.head, Reason: AsideElsewhere, Branch: refs.headBranch})
		}
	}
	if out.New, err = s.keep(ctx, st, aside, out.To); err != nil {
		return nil, err
	}
	if settled {
		st.Given = refs.own
	}
	st.Seen = refs.sum() + " " + out.To
	if err := s.writeTask(st); err != nil {
		return nil, err
	}
	if out.From != out.To {
		if _, err := hostGit(ctx, dir, nil, "update-ref", holdRefs+st.Key+"/branch", out.To); err != nil {
			return nil, err
		}
	}
	out.Aside, err = waiting(ctx, dir, st.Aside)
	return out, err
}

// whyNot says why the agent's commit own cannot follow on tip: "" when it
// can, "behind" when it holds nothing new.
func (s *Store) whyNot(ctx context.Context, st *taskState, own, tip string, onBranch bool) (string, error) {
	dir := st.dir()
	follows, err := isAncestor(ctx, dir, st.Given, own)
	if err != nil {
		return "", err
	}
	if on, err := isAncestor(ctx, dir, tip, own); err != nil {
		return "", err
	} else if on {
		if !onBranch {
			return AsideInUse, nil
		}
		elsewhere, err := checkedOutElsewhere(ctx, st)
		if err != nil || elsewhere {
			return AsideInUse, err
		}
		return "", nil
	}
	behind, err := isAncestor(ctx, dir, own, tip)
	if err != nil {
		return "", err
	}
	// A commit that is in what the folder was given is one the agent went
	// back to. Any other that the branch has, a person put there.
	back, err := isAncestor(ctx, dir, own, st.Given)
	switch {
	case err != nil:
		return "", err
	case behind && (follows || !back):
		return "behind", nil
	case follows:
		return AsideDiverged, nil
	}
	return AsideRewritten, nil
}

// keep makes aside the commits that are kept apart, each under a ref. One
// whose ref a person deleted stays deleted. Refs of earlier ones go when what
// they hold is in a later one or on the branch. It reports a commit that was
// not kept before.
func (s *Store) keep(ctx context.Context, st *taskState, aside []Aside, tip string) (bool, error) {
	dir, added := st.dir(), false
	for i := range aside {
		a := &aside[i]
		a.Ref = keptRefs + st.Key + "/" + a.Commit[:12]
		if slices.ContainsFunc(st.Aside, func(old Aside) bool { return old.Commit == a.Commit }) {
			continue
		}
		if _, err := hostGit(ctx, dir, nil, "update-ref", a.Ref, a.Commit); err != nil {
			return false, err
		}
		added = true
	}
	for _, old := range st.Aside {
		if slices.ContainsFunc(aside, func(a Aside) bool { return a.Commit == old.Commit }) {
			continue
		}
		held := []string{tip}
		for _, a := range aside {
			held = append(held, a.Commit)
		}
		for _, c := range held {
			if c == "" {
				continue
			}
			in, err := isAncestor(ctx, dir, old.Commit, c)
			if err != nil {
				return false, err
			}
			if !in {
				continue
			}
			if _, err := hostGit(ctx, dir, nil, "update-ref", "-d", old.Ref); err != nil {
				return false, err
			}
			break
		}
	}
	st.Aside = aside
	return added, nil
}

// waiting are the commits of aside whose ref is still there.
func waiting(ctx context.Context, dir string, aside []Aside) ([]Aside, error) {
	var out []Aside
	for _, a := range aside {
		commit, err := commitOf(ctx, dir, a.Ref)
		if err != nil {
			return nil, err
		}
		if commit == a.Commit {
			out = append(out, a)
		}
	}
	return out, nil
}

// checkedOutElsewhere reports whether another checkout than the workspace has
// the task's branch, whose files would no longer fit when it moves.
func checkedOutElsewhere(ctx context.Context, st *taskState) (bool, error) {
	if st.Branch == "" {
		return false, nil
	}
	if st.dir() == st.Workspace {
		if head, err := symbolicHead(ctx, st.Workspace); err != nil || head == st.Branch {
			return false, err
		}
	}
	path, err := hostGit(ctx, st.dir(), nil, "for-each-ref", worktreePathFormat, st.Branch)
	if err != nil || path == "" {
		return false, err
	}
	// A worktree that was removed can still be listed.
	_, err = os.Stat(path)
	return err == nil && realPath(path) != st.Top, nil
}

// moveBranch moves the task's branch from old to next, and the index of the
// workspace with it, so that the files there compare with the new commit. What
// a person had staged stays staged.
func moveBranch(ctx context.Context, st *taskState, old, next string) error {
	dir := st.dir()
	move := func() error {
		args := []string{"update-ref", "-m", "delta-agent: commits of task " + st.Key}
		if st.Branch == "" {
			args = append(args, "--no-deref")
		}
		from := old
		if from == "" {
			from = strings.Repeat("0", len(next))
		}
		_, err := hostGit(ctx, dir, nil, append(args, st.tipRev(), next, from)...)
		return err
	}
	if dir != st.Workspace {
		return move() // no files are left
	}
	head, err := symbolicHead(ctx, dir)
	if err != nil {
		return err
	}
	if head != st.Branch {
		return move() // the workspace has another branch by now
	}
	index := filepath.Join(st.GitDir, "index")
	work, unlock, err := lockIndex(ctx, index)
	if err != nil {
		return err
	}
	defer unlock()
	env := []string{"GIT_INDEX_FILE=" + work}
	from := old
	if from == "" {
		if from, err = hostGit(ctx, dir, nil, "hash-object", "-t", "tree", os.DevNull); err != nil {
			return err
		}
	}
	if _, err := hostGit(ctx, dir, env, "read-tree", "-i", "-m", from, next); err != nil {
		// Something staged is in the way: the commit wins, the files stay.
		if _, err := hostGit(ctx, dir, env, "read-tree", next); err != nil {
			return err
		}
	}
	if err := move(); err != nil {
		return err
	}
	if err := os.Rename(work, index); err != nil {
		return fmt.Errorf("git guard: %w", err)
	}
	return nil
}

// lockIndex takes Git's lock on index, which keeps any other git from changing
// it, and returns a copy to work on and what gives the lock back.
func lockIndex(ctx context.Context, index string) (work string, unlock func(), err error) {
	lock := index + ".lock"
	for start := time.Now(); ; {
		f, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err == nil {
			f.Close()
			break
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", nil, fmt.Errorf("git guard: %w", err)
		}
		if time.Since(start) > indexWait {
			return "", nil, fmt.Errorf("git guard: another git works in the folder (%s exists)", lock)
		}
		select {
		case <-ctx.Done():
			return "", nil, ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	work = index + ".delta-agent"
	unlock = func() {
		_ = os.Remove(work)
		_ = os.Remove(lock)
	}
	_ = os.Remove(work)
	data, err := os.ReadFile(index)
	if err == nil {
		var f *os.File
		if f, err = os.OpenFile(work, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644); err == nil {
			_, err = f.Write(data)
			err = errors.Join(err, f.Close())
		}
	} else if errors.Is(err, fs.ErrNotExist) {
		err = nil // git makes it
	}
	if err != nil {
		unlock()
		return "", nil, fmt.Errorf("git guard: %w", err)
	}
	return work, unlock, nil
}

// fetch brings commits, and what they need, from the task's folder into the
// repository, where refs hold them until done is called.
func (s *Store) fetch(ctx context.Context, st *taskState, root *os.Root, commits []string) (done func(), err error) {
	reader := filepath.Join(s.taskDir(st.Key), "reader")
	if err := os.RemoveAll(reader); err != nil {
		return nil, fmt.Errorf("git guard: %w", err)
	}
	defer os.RemoveAll(reader)
	for _, d := range []string{"objects/info", "objects/pack", "refs/heads"} {
		if err := os.MkdirAll(filepath.Join(reader, filepath.FromSlash(d)), 0o700); err != nil {
			return nil, fmt.Errorf("git guard: %w", err)
		}
	}
	stores, err := objectStores(filepath.Join(st.Common, "objects"))
	if err != nil {
		return nil, err
	}
	if err := copyObjects(ctx, root, filepath.Join(reader, "objects"), stores); err != nil {
		return nil, err
	}
	config := "[core]\n\trepositoryformatversion = 0\n\tbare = true\n"
	if len(commits[0]) == 64 {
		config = "[core]\n\trepositoryformatversion = 1\n\tbare = true\n[extensions]\n\tobjectformat = sha256\n"
	}
	files := map[string]string{
		"HEAD": "ref: refs/heads/0\n", "config": config,
		"objects/info/alternates": strings.Join(stores, "\n") + "\n",
	}
	for i, c := range commits {
		files["refs/heads/"+strconv.Itoa(i)] = c + "\n"
	}
	// The repository's own, never the agent's: it says where history ends.
	if shallow, err := os.ReadFile(filepath.Join(st.Common, "shallow")); err == nil {
		files["shallow"] = string(shallow)
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(reader, filepath.FromSlash(name)), []byte(text), 0o600); err != nil {
			return nil, fmt.Errorf("git guard: %w", err)
		}
	}
	into := incomingRefs + st.Key + "/"
	dir := st.dir()
	done = func() {
		ctx := context.WithoutCancel(ctx)
		for i := range commits {
			_, _ = hostGit(ctx, dir, nil, "update-ref", "-d", into+strconv.Itoa(i))
		}
	}
	args := []string{"-c", "fetch.fsckObjects=true", "-c", "transfer.fsckObjects=true", "-c", "fetch.writeCommitGraph=false",
		"fetch", "--quiet", "--no-tags", "--no-prune", "--no-write-fetch-head", "--no-auto-maintenance", reader}
	for i := range commits {
		args = append(args, "+refs/heads/"+strconv.Itoa(i)+":"+into+strconv.Itoa(i))
	}
	if _, err := hostGit(ctx, dir, nil, args...); err != nil {
		done()
		return nil, fmt.Errorf("the repository refused the task's commits: %w", err)
	}
	return done, nil
}

var (
	looseDirRE  = regexp.MustCompile(`^[0-9a-f]{2}$`)
	looseFileRE = regexp.MustCompile(`^(?:[0-9a-f]{38}|[0-9a-f]{62})$`)
	packFileRE  = regexp.MustCompile(`^pack-[0-9a-f]{40,64}\.(?:pack|idx)$`)
	lfsFileRE   = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// copyObjects copies the object files of a task's folder that the stores lack
// to dst. Loose ones go first: a repack in between leaves them in a pack.
func copyObjects(ctx context.Context, root *os.Root, dst string, stores []string) error {
	left := int64(maxTakeBytes)
	dirs, err := listRooted(root, "objects")
	if err != nil {
		return err
	}
	copyAll := func(dir string, match *regexp.Regexp) error {
		names, err := listRooted(root, "objects/"+dir)
		if err != nil {
			return err
		}
		for _, name := range names {
			if !match.MatchString(name) || slices.ContainsFunc(stores, func(store string) bool {
				_, err := os.Lstat(filepath.Join(store, dir, name))
				return err == nil
			}) {
				continue
			}
			if err := os.MkdirAll(filepath.Join(dst, dir), 0o700); err != nil {
				return fmt.Errorf("git guard: %w", err)
			}
			if err := copyRooted(ctx, root, "objects/"+dir+"/"+name, filepath.Join(dst, dir, name), nil, &left); err != nil {
				return err
			}
		}
		return nil
	}
	for _, d := range dirs {
		if looseDirRE.MatchString(d) {
			if err := copyAll(d, looseFileRE); err != nil {
				return err
			}
		}
	}
	return copyAll("pack", packFileRE)
}

// takeLFS copies the Git LFS files the agent added to the repository's, each
// only when it holds what its name says.
func takeLFS(ctx context.Context, root *os.Root, dir, common string) (int, error) {
	first, err := listRooted(root, "lfs/objects")
	if err != nil || len(first) == 0 {
		return 0, err
	}
	settings, err := repositoryConfig(ctx, dir)
	if err != nil {
		return 0, err
	}
	store, left, count := lfsObjects(common, settings), int64(maxTakeBytes), 0
	for _, a := range first {
		if !looseDirRE.MatchString(a) {
			continue
		}
		second, err := listRooted(root, "lfs/objects/"+a)
		if err != nil {
			return count, err
		}
		for _, b := range second {
			if !looseDirRE.MatchString(b) {
				continue
			}
			names, err := listRooted(root, "lfs/objects/"+a+"/"+b)
			if err != nil {
				return count, err
			}
			for _, name := range names {
				to := filepath.Join(store, a, b, name)
				if !lfsFileRE.MatchString(name) || name[:4] != a+b {
					continue
				}
				if _, err := os.Lstat(to); err == nil {
					continue
				}
				if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
					return count, fmt.Errorf("git guard: %w", err)
				}
				hash := sha256.New()
				tmp := to + ".delta-agent"
				err := copyRooted(ctx, root, "lfs/objects/"+a+"/"+b+"/"+name, tmp, hash, &left)
				if err == nil && hex.EncodeToString(hash.Sum(nil)) == name {
					if err = os.Rename(tmp, to); err == nil {
						count++
					}
				}
				_ = os.Remove(tmp)
				if err != nil {
					return count, err
				}
			}
		}
	}
	return count, nil
}

// copyRooted copies one plain file out of a task's folder. One that is gone
// by now, or is no plain file, is passed over.
func copyRooted(ctx context.Context, root *os.Root, name, to string, also io.Writer, left *int64) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	in, err := openRooted(root, name)
	if in == nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("git guard: %w", err)
	}
	var w io.Writer = out
	if also != nil {
		w = io.MultiWriter(out, also)
	}
	n, err := io.Copy(w, io.LimitReader(in, *left+1))
	*left -= n
	if err = errors.Join(err, out.Close()); err != nil {
		return fmt.Errorf("git guard: %w", err)
	}
	if *left < 0 {
		return fmt.Errorf("git guard: the task's new objects are larger than %d GiB", maxTakeBytes>>30)
	}
	return nil
}

// openRooted opens a plain file of a task's folder, nil when there is none.
// A pipe does not hold it up.
func openRooted(root *os.Root, name string) (*os.File, error) {
	name = filepath.FromSlash(name)
	if info, err := root.Lstat(name); err != nil || !info.Mode().IsRegular() {
		if err == nil || errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return nil, nil
		}
		return nil, fmt.Errorf("git guard: %w", err)
	}
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("git guard: %w", err)
	}
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, err
	}
	return f, nil
}

// readRooted is the text of a small plain file of a task's folder, "" when
// there is none.
func readRooted(root *os.Root, name string, limit int64) (string, error) {
	f, err := openRooted(root, name)
	if f == nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return "", fmt.Errorf("git guard: %w", err)
	}
	if int64(len(b)) > limit {
		return "", fmt.Errorf("git guard: %s in the task's Git folder is too large", name)
	}
	return strings.TrimSpace(string(b)), nil
}

// listRooted are the names in a folder of a task's folder, sorted; none when
// it is not there or is a link.
func listRooted(root *os.Root, name string) ([]string, error) {
	name = filepath.FromSlash(name)
	info, err := root.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || err == nil && !info.IsDir() {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("git guard: %w", err)
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, fmt.Errorf("git guard: %w", err)
	}
	defer f.Close()
	names, err := f.Readdirnames(-1)
	if err != nil {
		return nil, fmt.Errorf("git guard: %w", err)
	}
	slices.Sort(names)
	return names, nil
}

// taskRefs are the branches of a task's folder.
type taskRefs struct {
	// own is the commit of the task's branch, head what is checked out and
	// headBranch its branch.
	own, head, headBranch string
	onBranch              bool
	others                []string
	all                   []string
}

// sum identifies the state of the refs.
func (r *taskRefs) sum() string {
	h := sha256.Sum256([]byte(r.own + "\n" + r.head + "\n" + r.headBranch + "\n" + strings.Join(r.all, "\n")))
	return hex.EncodeToString(h[:16])
}

var commitRE = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)

// readTaskRefs reads the branches of a task's folder from its files. Nothing
// in them is followed but HEAD's branch.
func readTaskRefs(root *os.Root, st *taskState) (*taskRefs, error) {
	heads := map[string]string{}
	packed, err := readRooted(root, "packed-refs", maxPackedRefs)
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(packed, "\n") {
		commit, ref, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok && commitRE.MatchString(commit) && strings.HasPrefix(ref, "refs/heads/") && len(heads) < maxTaskRefs {
			heads[ref] = commit
		}
	}
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		names, err := listRooted(root, dir)
		if err != nil {
			return err
		}
		for _, name := range names {
			ref := dir + "/" + name
			if len(heads) >= maxTaskRefs && ref != st.Branch {
				continue
			}
			text, err := readRooted(root, ref, gitFileLimit)
			if err != nil {
				return err
			}
			if commitRE.MatchString(text) {
				heads[ref] = text
			} else if depth > 0 {
				if err := walk(ref, depth-1); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk("refs/heads", 12); err != nil {
		return nil, err
	}
	head, err := readRooted(root, "HEAD", gitFileLimit)
	if err != nil {
		return nil, err
	}
	r := &taskRefs{}
	if branch, ok := strings.CutPrefix(head, "ref: "); ok {
		r.head, r.headBranch = heads[branch], shortRef(branch)
		r.onBranch = branch == st.Branch
	} else if commitRE.MatchString(head) {
		r.head, r.onBranch = head, st.Branch == ""
	}
	if st.Branch == "" {
		if r.onBranch {
			r.own = r.head
		}
	} else {
		r.own = heads[st.Branch]
	}
	for ref, commit := range heads {
		r.all = append(r.all, ref+" "+commit)
		if ref != st.Branch && ref != st.Target {
			r.others = append(r.others, shortRef(ref))
		}
	}
	slices.Sort(r.all)
	slices.Sort(r.others)
	return r, nil
}

func shortRef(ref string) string { return strings.TrimPrefix(ref, "refs/heads/") }

func countNew(ctx context.Context, dir, old, next string) (int, error) {
	args := []string{"rev-list", "--count", next}
	if old != "" {
		args = append(args, "^"+old)
	}
	out, err := hostGit(ctx, dir, nil, args...)
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(out)
}
