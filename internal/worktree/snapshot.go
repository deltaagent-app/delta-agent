package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"deltaagent.app/delta-agent/internal/childproc"
	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
)

// ErrSnapshotMissing means a recorded snapshot tree is no longer in the
// repository's object store. Snapshot trees are not referenced by any ref, so
// a `git gc` that prunes unreachable objects (two weeks old by default) can
// remove them.
var ErrSnapshotMissing = errors.New("worktree: snapshot is no longer in the repository")

// Snapshot records the working tree that contains dir as a git tree object and
// returns its id. Tracked edits, deletions and untracked files that are not
// ignored are all part of the tree, so a later snapshot diffed against this one
// shows exactly what changed in between, whatever was dirty before.
//
// It never touches the checkout: no file, no HEAD, no ref and not the real
// index. The work happens in a temporary index (GIT_INDEX_FILE) seeded from a
// copy of the real one, so unchanged files are recognised by their stat data
// instead of being hashed again. The only side effect is new blob and tree
// objects in the object store, which git gc prunes once they are old and
// unreferenced.
func Snapshot(ctx context.Context, dir string) (string, error) {
	root, err := Toplevel(ctx, dir)
	if err != nil {
		return "", err
	}
	return snapshotRoot(ctx, root)
}

func snapshotRoot(ctx context.Context, root string) (string, error) {
	return temporarySnapshot(ctx, root, false, func(tree string, _ []string) (string, error) { return tree, nil })
}

// temporarySnapshot keeps the index temporary in both modes. A read-only
// comparison also puts new objects outside the repository and borrows its
// existing objects as an alternate store.
func temporarySnapshot[T any](ctx context.Context, root string, readOnly bool, use func(string, []string) (T, error)) (T, error) {
	var zero T
	tmp, err := os.MkdirTemp("", "platform-snapshot-")
	if err != nil {
		return zero, fmt.Errorf("worktree: snapshot: %w", err)
	}
	defer os.RemoveAll(tmp)
	index := filepath.Join(tmp, "index")
	var env []string
	if readOnly {
		objects, err := git(ctx, root, "rev-parse", "--path-format=absolute", "--git-path", "objects")
		if err != nil {
			return zero, err
		}
		dir := filepath.Join(tmp, "objects")
		if err := os.Mkdir(dir, 0o700); err != nil {
			return zero, err
		}
		env = []string{"GIT_OBJECT_DIRECTORY=" + dir, "GIT_ALTERNATE_OBJECT_DIRECTORIES=" + strconv.Quote(trimNL(objects)),
			"GIT_NO_LAZY_FETCH=1", "GIT_OPTIONAL_LOCKS=0"}
	}
	seeded := seedIndex(ctx, root, index)
	tree, err := writeSnapshotTree(ctx, root, index, env...)
	if err != nil && seeded {
		// A seed git cannot read (an index format or extension it rejects in
		// a copy) must not cost the snapshot: build it from scratch instead.
		_ = os.Remove(index)
		tree, err = writeSnapshotTree(ctx, root, index, env...)
	}
	if err != nil {
		return zero, fmt.Errorf("worktree: snapshot %s: %w", root, err)
	}
	return use(tree, env)
}

// writeSnapshotTree stages the whole working tree into index and writes it as a
// tree object. fsmonitor is off so the copied index's token is never trusted.
func writeSnapshotTree(ctx context.Context, root, index string, objectEnv ...string) (string, error) {
	env := append([]string{"GIT_INDEX_FILE=" + index}, objectEnv...)
	args := []string{"-c", "core.fsmonitor=false"}
	if len(objectEnv) > 0 {
		args = append(args, "-c", "core.splitIndex=false")
	}
	if err := addAll(ctx, root, env, args); err != nil {
		return "", err
	}
	out, err := gitEnv(ctx, root, env, append(args, "write-tree")...)
	if err != nil {
		return "", err
	}
	tree := strings.TrimSpace(out)
	if tree == "" {
		return "", errors.New("write-tree returned no tree")
	}
	return tree, nil
}

// addAll stages the whole work tree at root into the index env names, without
// entering a nested repository. options go before git's subcommand.
func addAll(ctx context.Context, root string, env, options []string) error {
	nested, err := dropNested(ctx, root, env, options)
	if err != nil {
		return err
	}
	if _, err := gitEnv(ctx, root, env, slices.Concat(options, []string{"add", "-A", "--", "."})...); err != nil {
		return err
	}
	return keepNested(ctx, root, env, options, nested)
}

// nestedEntry is a repository nested in the work tree, as the index records
// it: a commit at a path.
type nestedEntry struct{ object, path string }

// nestedEntries lists the nested repositories in the index env names.
func nestedEntries(ctx context.Context, root string, env, options []string) ([]nestedEntry, error) {
	out, err := gitEnv(ctx, root, env, slices.Concat(options, []string{"ls-files", "-s", "-z"})...)
	if err != nil {
		return nil, err
	}
	var nested []nestedEntry
	for rec := range strings.SplitSeq(out, "\x00") {
		// <mode> SP <object> SP <stage> TAB <path>
		meta, path, _ := strings.Cut(rec, "\t")
		if f := strings.Fields(meta); len(f) == 3 && f[0] == nestedMode {
			nested = append(nested, nestedEntry{f[1], path})
		}
	}
	return nested, nil
}

// nestedMode is the index mode of a nested repository.
const nestedMode = "160000"

// dropNested takes the nested repositories out of the temporary index and
// returns them. To see whether a recorded one changed, git add runs git status
// in it, under that repository's own configuration, and nothing on the
// command line stops it. One that the index does not know is only asked for
// its commit.
func dropNested(ctx context.Context, root string, env, options []string) ([]nestedEntry, error) {
	nested, err := nestedEntries(ctx, root, env, options)
	if err != nil || len(nested) == 0 {
		return nil, err
	}
	var paths strings.Builder
	for _, n := range nested {
		paths.WriteString(n.path + "\x00")
	}
	return nested, gitInput(ctx, root, env, paths.String(), slices.Concat(options, []string{"update-index", "--force-remove", "-z", "--stdin"})...)
}

// keepNested puts back the nested repositories that git add did not find again
// although their folder is there: a submodule that is not checked out.
func keepNested(ctx context.Context, root string, env, options []string, nested []nestedEntry) error {
	var entries strings.Builder
	for _, n := range nested {
		dir := filepath.Join(root, filepath.FromSlash(n.path))
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
			continue
		}
		if left, err := os.ReadDir(dir); err != nil || len(left) > 0 {
			continue
		}
		entries.WriteString(nestedMode + " " + n.object + "\t" + n.path + "\x00")
	}
	if entries.Len() == 0 {
		return nil
	}
	return gitInput(ctx, root, env, entries.String(), slices.Concat(options, []string{"update-index", "-z", "--index-info"})...)
}

// seedIndex copies the real index to path and keeps its modification time, so
// git's racy-entry check behaves exactly as it would on the original. It
// reports whether a seed was written; without one the snapshot hashes every
// file, which is slower but equally correct.
func seedIndex(ctx context.Context, root, path string) bool {
	out, err := git(ctx, root, "rev-parse", "--git-path", "index")
	if err != nil {
		return false
	}
	real := strings.TrimSpace(out)
	if real == "" {
		return false
	}
	if !filepath.IsAbs(real) {
		real = filepath.Join(root, real)
	}
	src, err := os.Open(real)
	if err != nil {
		return false
	}
	defer src.Close()
	info, err := src.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return false
	}
	_, copyErr := io.Copy(dst, src)
	closeErr := dst.Close()
	if copyErr != nil || closeErr != nil {
		_ = os.Remove(path)
		return false
	}
	_ = os.Chtimes(path, info.ModTime(), info.ModTime())
	return true
}

// SnapshotDiff compares the snapshot baseTree with a fresh snapshot of the
// working tree that contains dir. The result has the same shape as a worktree
// diff: the file list, per-file line counts and one unified patch, with paths
// relative to the repository root. Untracked files are part of both snapshots,
// so a new file is reported as added.
func SnapshotDiff(ctx context.Context, dir, baseTree string) (*model.DiffResult, error) {
	return snapshotDiff(ctx, dir, baseTree, false)
}

// SnapshotDiffSummary compares a shared checkout without writing objects to
// its repository or constructing the unified patch.
func SnapshotDiffSummary(ctx context.Context, dir, baseTree string) (*model.DiffResult, error) {
	return snapshotDiff(ctx, dir, baseTree, true)
}

func snapshotDiff(ctx context.Context, dir, baseTree string, summary bool) (*model.DiffResult, error) {
	baseTree = strings.TrimSpace(baseTree)
	if baseTree == "" {
		return nil, errors.New("worktree: base tree is required")
	}
	root, err := Toplevel(ctx, dir)
	if err != nil {
		return nil, err
	}
	if _, err := gitEnv(ctx, root, []string{"GIT_NO_LAZY_FETCH=1"}, "cat-file", "-e", baseTree+"^{tree}"); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrSnapshotMissing, baseTree)
	}
	return temporarySnapshot(ctx, root, summary, func(current string, env []string) (*model.DiffResult, error) {
		return compareSnapshot(ctx, root, baseTree, current, env, summary)
	})
}

func compareSnapshot(ctx context.Context, root, baseTree, current string, env []string, summary bool) (*model.DiffResult, error) {
	// Fixed prefixes: a user's diff.noprefix or diff.mnemonicPrefix must not
	// change the paths the review UI reads from the patch headers.
	diffArgs := func(extra ...string) []string {
		args := []string{"diff", "--no-color", "--no-ext-diff", "--src-prefix=a/", "--dst-prefix=b/"}
		args = append(args, extra...)
		return append(args, baseTree, current, "--")
	}
	var patch string
	if !summary {
		var err error
		patch, err = gitEnv(ctx, root, env, diffArgs()...)
		if err != nil {
			return nil, fmt.Errorf("worktree: diff: %w", err)
		}
	}
	statusOut, err := gitEnv(ctx, root, env, diffArgs("--name-status")...)
	if err != nil {
		return nil, fmt.Errorf("worktree: diff names: %w", err)
	}
	numstatOut, err := gitEnv(ctx, root, env, diffArgs("--numstat")...)
	if err != nil {
		return nil, fmt.Errorf("worktree: diff stats: %w", err)
	}

	entries := parseNameStatus(statusOut)
	stats := parseNumStat(numstatOut)
	files := make([]model.DiffFile, 0, len(entries))
	for _, e := range entries {
		if len(files) >= maxDiffFiles {
			break
		}
		f := model.DiffFile{Path: e.path, Status: statusName(e.code)}
		if st, ok := stats[e.path]; ok {
			f.Additions, f.Deletions, f.Binary = st.adds, st.dels, st.binary
		}
		files = append(files, f)
	}
	if len(patch) > maxPatchBytes {
		patch = patch[:maxPatchBytes]
	}

	// An unborn branch has no HEAD to name; the diff is still valid.
	branch := ""
	if out, err := git(ctx, root, "rev-parse", "--abbrev-ref", "HEAD"); err == nil {
		branch = strings.TrimSpace(out)
	}
	return &model.DiffResult{
		Mode:         model.DiffModeSnapshot,
		BaseTree:     baseTree,
		Branch:       branch,
		WorktreePath: root,
		Files:        files,
		Patch:        patch,
		Truncated:    len(entries) > maxDiffFiles,
	}, nil
}

// Toplevel resolves the root of the work tree that contains dir. A directory
// outside any git work tree, or a machine without git, is ErrNotRepository.
func Toplevel(ctx context.Context, dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", fmt.Errorf("%w: no directory", ErrNotRepository)
	}
	out, err := git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if errors.Is(err, ErrRepositoryChanged) {
			return "", err
		}
		return "", fmt.Errorf("%w: %s", ErrNotRepository, dir)
	}
	root := strings.TrimSpace(out)
	if root == "" {
		return "", fmt.Errorf("%w: %s", ErrNotRepository, dir)
	}
	return root, nil
}

// HeadCommit returns the commit HEAD points at in the checkout that holds
// dir. A directory outside git is ErrNotRepository; a repository without a
// commit yet is ErrNoCommit.
func HeadCommit(ctx context.Context, dir string) (string, error) {
	root, err := Toplevel(ctx, dir)
	if err != nil {
		return "", err
	}
	out, err := git(ctx, root, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", ErrNoCommit
	}
	return trimNL(strings.TrimSpace(out)), nil
}

// gitEnv is git with extra environment entries. Later entries win, so env
// overrides anything the server inherited.
func gitEnv(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	full := append([]string{"-C", dir}, args...)
	cmd, err := gitguard.Command(ctx, dir, args...)
	if err != nil {
		return "", err
	}
	cmd.Env = append(cmd.Environ(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := childproc.Run(cmd); err != nil {
		return stdout.String(), &CommandError{Args: full, Err: err, Stderr: stderr.String()}
	}
	return stdout.String(), nil
}

// gitInput is gitEnv with input on standard input, its output dropped.
func gitInput(ctx context.Context, dir string, env []string, input string, args ...string) error {
	cmd, err := gitguard.Command(ctx, dir, args...)
	if err != nil {
		return err
	}
	cmd.Env = append(cmd.Environ(), env...)
	cmd.Stdin = strings.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := childproc.Run(cmd); err != nil {
		return &CommandError{Args: append([]string{"-C", dir}, args...), Err: err, Stderr: stderr.String()}
	}
	return nil
}

// MergeBase is the best common ancestor of commits a and b (any revisions)
// in the repository that holds dir. Unrelated histories are an error.
func MergeBase(ctx context.Context, dir, a, b string) (string, error) {
	out, err := git(ctx, dir, "merge-base", a, b)
	if err != nil {
		return "", err
	}
	base := trimNL(strings.TrimSpace(out))
	if base == "" {
		return "", fmt.Errorf("worktree: %s and %s have no merge base", a, b)
	}
	return base, nil
}
