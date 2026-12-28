package worktree

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func diffFile(files []model.DiffFile, path string) (model.DiffFile, bool) {
	for _, f := range files {
		if f.Path == path {
			return f, true
		}
	}
	return model.DiffFile{}, false
}

// realIndex reads the checkout's index file so a test can prove a snapshot
// never rewrote it.
func realIndex(t *testing.T, repo string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repo, ".git", "index"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestSnapshotDiffIgnoresChangesBeforeTheSnapshot(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	writeFile(t, filepath.Join(repo, "b.txt"), "keep\n")
	writeFile(t, filepath.Join(repo, "gone.txt"), "bye\n")
	writeFile(t, filepath.Join(repo, ".gitignore"), "*.log\n")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "more")

	// The checkout is dirty before the run: a tracked edit, a staged edit and
	// an untracked file. None of it may show up as the task's change.
	writeFile(t, filepath.Join(repo, "a.txt"), "dirty before\n")
	writeFile(t, filepath.Join(repo, "b.txt"), "staged before\n")
	runGit(t, repo, "add", "b.txt")
	writeFile(t, filepath.Join(repo, "pre.txt"), "untracked before\n")
	statusBefore := runGit(t, repo, "status", "--porcelain")
	indexBefore := realIndex(t, repo)

	base, err := Snapshot(ctx, repo)
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if len(base) < 40 {
		t.Fatalf("tree id = %q", base)
	}
	if got := runGit(t, repo, "status", "--porcelain"); got != statusBefore {
		t.Fatalf("snapshot changed git status:\nbefore %q\nafter  %q", statusBefore, got)
	}
	if !bytes.Equal(realIndex(t, repo), indexBefore) {
		t.Fatal("snapshot rewrote the real index")
	}

	empty, err := SnapshotDiff(ctx, repo, base)
	if err != nil {
		t.Fatalf("SnapshotDiff (no change): %v", err)
	}
	if len(empty.Files) != 0 || empty.Patch != "" {
		t.Fatalf("diff right after the snapshot = %+v", empty)
	}

	// The task's work: a new untracked file, a deleted tracked file, an edit on
	// top of the pre-existing dirt and an ignored file.
	writeFile(t, filepath.Join(repo, "new.txt"), "fresh\n")
	if err := os.Remove(filepath.Join(repo, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repo, "a.txt"), "dirty before\nand after\n")
	writeFile(t, filepath.Join(repo, "debug.log"), "noise\n")

	diff, err := SnapshotDiff(ctx, repo, base)
	if err != nil {
		t.Fatalf("SnapshotDiff: %v", err)
	}
	if diff.Mode != model.DiffModeSnapshot || diff.BaseTree != base || diff.BaseCommit != "" {
		t.Fatalf("diff header = %+v", diff)
	}
	if diff.Branch != "main" {
		t.Fatalf("branch = %q, want main", diff.Branch)
	}
	if real, _ := filepath.EvalSymlinks(repo); diff.WorktreePath != real && diff.WorktreePath != repo {
		t.Fatalf("root = %q, want %q", diff.WorktreePath, repo)
	}
	if f, ok := diffFile(diff.Files, "new.txt"); !ok || f.Status != "added" || f.Additions != 1 {
		t.Fatalf("new file = %+v (ok %v) in %+v", f, ok, diff.Files)
	}
	if f, ok := diffFile(diff.Files, "gone.txt"); !ok || f.Status != "deleted" || f.Deletions != 1 {
		t.Fatalf("deleted file = %+v (ok %v)", f, ok)
	}
	if f, ok := diffFile(diff.Files, "a.txt"); !ok || f.Status != "modified" || f.Additions != 1 || f.Deletions != 0 {
		t.Fatalf("edited file = %+v (ok %v)", f, ok)
	}
	for _, path := range []string{"b.txt", "pre.txt", "debug.log"} {
		if _, ok := diffFile(diff.Files, path); ok {
			t.Fatalf("%s changed before the snapshot (or is ignored) but is in the diff: %+v", path, diff.Files)
		}
	}
	if len(diff.Files) != 3 {
		t.Fatalf("files = %+v, want 3", diff.Files)
	}
	for _, want := range []string{"+++ b/new.txt", "+fresh", "--- a/gone.txt", "+and after"} {
		if !strings.Contains(diff.Patch, want) {
			t.Fatalf("patch misses %q:\n%s", want, diff.Patch)
		}
	}
	if strings.Contains(diff.Patch, "dirty before\n-") || strings.Contains(diff.Patch, "+untracked before") {
		t.Fatalf("patch holds pre-existing changes:\n%s", diff.Patch)
	}
}

func TestSnapshotHonoursDiffPrefixConfig(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	runGit(t, repo, "config", "diff.noprefix", "true")
	base, err := Snapshot(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repo, "a.txt"), "two\n")
	diff, err := SnapshotDiff(ctx, repo, base)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff.Patch, "diff --git a/a.txt b/a.txt") {
		t.Fatalf("patch lost the a/ b/ prefixes:\n%s", diff.Patch)
	}
}

func TestSnapshotFromSubdirectoryCoversTheRepository(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	sub := filepath.Join(repo, "pkg")
	writeFile(t, filepath.Join(sub, "x.go"), "package pkg\n")
	base, err := Snapshot(ctx, sub)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repo, "top.txt"), "top\n")
	diff, err := SnapshotDiff(ctx, sub, base)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := diffFile(diff.Files, "top.txt"); !ok || len(diff.Files) != 1 {
		t.Fatalf("files = %+v, want top.txt relative to the repository root", diff.Files)
	}
}

func TestSnapshotUnbornBranch(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	repo := t.TempDir()
	runGit(t, repo, "init", "-b", "main")
	writeFile(t, filepath.Join(repo, "draft.txt"), "draft\n")
	base, err := Snapshot(ctx, repo)
	if err != nil {
		t.Fatalf("Snapshot of a repository without commits: %v", err)
	}
	writeFile(t, filepath.Join(repo, "draft.txt"), "draft\nmore\n")
	diff, err := SnapshotDiff(ctx, repo, base)
	if err != nil {
		t.Fatal(err)
	}
	if f, ok := diffFile(diff.Files, "draft.txt"); !ok || f.Additions != 1 {
		t.Fatalf("files = %+v", diff.Files)
	}
}

func TestSnapshotNotARepository(t *testing.T) {
	requireGit(t)
	ctx := context.Background()
	dir := t.TempDir()
	if _, err := Snapshot(ctx, dir); !errors.Is(err, ErrNotRepository) {
		t.Fatalf("Snapshot(non-git) = %v, want ErrNotRepository", err)
	}
	if _, err := SnapshotDiff(ctx, dir, "4b825dc642cb6eb9a060e54bf8d69288fbee4904"); !errors.Is(err, ErrNotRepository) {
		t.Fatalf("SnapshotDiff(non-git) = %v, want ErrNotRepository", err)
	}
}

func TestSnapshotDiffMissingTree(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	_, err := SnapshotDiff(ctx, repo, strings.Repeat("ab", 20))
	if !errors.Is(err, ErrSnapshotMissing) {
		t.Fatalf("SnapshotDiff(unknown tree) = %v, want ErrSnapshotMissing", err)
	}
}

func TestSnapshotFallsBackWhenTheSeedIsUnreadable(t *testing.T) {
	ctx := context.Background()
	repo := newTestRepo(t)
	root, err := Toplevel(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	// A seed git rejects must not cost the snapshot.
	index := filepath.Join(t.TempDir(), "index")
	if err := os.WriteFile(index, []byte("not an index"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := writeSnapshotTree(ctx, root, index); err == nil {
		t.Fatal("a corrupt seed should fail on its own")
	}
	if err := os.Remove(index); err != nil {
		t.Fatal(err)
	}
	if _, err := writeSnapshotTree(ctx, root, index); err != nil {
		t.Fatalf("unseeded snapshot: %v", err)
	}
}

func TestSnapshotDiffSummaryKeepsNewObjectsOutOfRepository(t *testing.T) {
	ctx := t.Context()
	repo := newTestRepo(t)
	base, err := Snapshot(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(repo, "new.txt"), "new content\nsecond line\n")
	before := runGit(t, repo, "count-objects", "-v")
	diff, err := SnapshotDiffSummary(ctx, repo, base)
	if err != nil {
		t.Fatal(err)
	}
	if diff.Patch != "" || len(diff.Files) != 1 || diff.Files[0].Path != "new.txt" || diff.Files[0].Additions != 2 {
		t.Fatalf("unexpected summary: %+v", diff)
	}
	if after := runGit(t, repo, "count-objects", "-v"); before != after {
		t.Fatalf("object count changed: before %q after %q", before, after)
	}
}
