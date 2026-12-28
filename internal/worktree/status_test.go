package worktree

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestParseStatus(t *testing.T) {
	out := "# branch.oid abc\x00" +
		"1 .M N... 100644 100644 100644 aaa aaa proj/mod.txt\x00" +
		"1 A. N... 000000 100644 100644 000 bbb proj/new file.txt\x00" +
		"1 .D N... 100644 100644 000000 ccc ccc proj/gone.txt\x00" +
		"1 MM N... 100644 100644 100644 ddd eee proj/both.txt\x00" +
		"2 R. N... 100644 100644 100644 fff fff R100 proj/renamed.txt\x00proj/old.txt\x00" +
		"u UU N... 100644 100644 100644 100644 h1 h2 h3 proj/conflict.txt\x00" +
		"? proj/scratch/\x00" +
		"! proj/bin/\x00" +
		"1 .M N... 100644 100644 100644 aaa aaa other/outside.txt\x00" +
		"! proj/\x00"
	got, truncated := parseStatus(out, "proj/")
	want := []model.GitPathStatus{
		{Path: "mod.txt", Status: model.GitModified},
		{Path: "new file.txt", Status: model.GitAdded},
		{Path: "gone.txt", Status: model.GitDeleted},
		{Path: "both.txt", Status: model.GitModified},
		{Path: "renamed.txt", Status: model.GitRenamed},
		{Path: "conflict.txt", Status: model.GitConflicted},
		{Path: "scratch", Status: model.GitUntracked},
		{Path: "bin", Status: model.GitIgnored},
	}
	if truncated || !reflect.DeepEqual(got, want) {
		t.Fatalf("parseStatus = %+v (truncated %v)\nwant %+v", got, truncated, want)
	}
}

func TestParseStatusBranch(t *testing.T) {
	for _, tc := range []struct {
		out, branch, head string
		detached          bool
	}{
		{"# branch.oid abc123\x00# branch.head feature/x\x00# branch.upstream origin/feature/x\x00? f\x00", "feature/x", "abc123", false},
		{"# branch.oid abc123\x00# branch.head (detached)\x00", "", "abc123", true},
		{"# branch.oid (initial)\x00# branch.head main\x00", "main", "", false},
		{"? f\x00# branch.head late\x00", "", "", false},
	} {
		branch, head, detached := parseStatusBranch(tc.out)
		if branch != tc.branch || head != tc.head || detached != tc.detached {
			t.Errorf("parseStatusBranch(%q) = %q, %q, %v; want %q, %q, %v",
				tc.out, branch, head, detached, tc.branch, tc.head, tc.detached)
		}
	}
}

func TestParseStatusCaps(t *testing.T) {
	out := ""
	for range MaxStatusEntries + 3 {
		out += "? f\x00"
	}
	got, truncated := parseStatus(out, "")
	if len(got) != MaxStatusEntries || !truncated {
		t.Fatalf("len = %d truncated = %v", len(got), truncated)
	}
}

func TestStatusOfProjectFolder(t *testing.T) {
	repo := newTestRepo(t)
	sub := filepath.Join(repo, "app")
	writeFile(t, filepath.Join(sub, "keep.txt"), "one\n")
	writeFile(t, filepath.Join(sub, "old.txt"), "old\n")
	writeFile(t, filepath.Join(sub, "move.txt"), "move me\n")
	writeFile(t, filepath.Join(sub, ".gitignore"), "bin/\n")
	runGit(t, repo, "add", ".")
	runGit(t, repo, "commit", "-m", "app")

	writeFile(t, filepath.Join(sub, "keep.txt"), "two\n")
	writeFile(t, filepath.Join(sub, "staged.txt"), "new\n")
	runGit(t, repo, "add", "app/staged.txt")
	if err := os.Remove(filepath.Join(sub, "old.txt")); err != nil {
		t.Fatal(err)
	}
	runGit(t, repo, "mv", "app/move.txt", "app/moved.txt")
	writeFile(t, filepath.Join(sub, "scratch", "a.txt"), "x\n")
	writeFile(t, filepath.Join(sub, "scratch", "b.txt"), "y\n")
	writeFile(t, filepath.Join(sub, "bin", "app"), "binary\n")
	writeFile(t, filepath.Join(repo, "a.txt"), "changed outside the project\n")

	status, err := Status(context.Background(), sub)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]model.GitFileStatus{}
	for _, entry := range status.Entries {
		got[entry.Path] = entry.Status
	}
	want := map[string]model.GitFileStatus{
		"keep.txt":   model.GitModified,
		"staged.txt": model.GitAdded,
		"old.txt":    model.GitDeleted,
		"moved.txt":  model.GitRenamed,
		"scratch":    model.GitUntracked,
		"bin":        model.GitIgnored,
	}
	if !status.Git || !reflect.DeepEqual(got, want) {
		t.Fatalf("status = %+v\nwant %+v", status, want)
	}
	if status.Branch != "main" || status.Detached || len(status.Head) < 40 {
		t.Fatalf("branch = %q detached = %v head = %q; want main at a full commit id", status.Branch, status.Detached, status.Head)
	}
	if _, err := os.Stat(filepath.Join(repo, ".git", "index.lock")); !os.IsNotExist(err) {
		t.Fatalf("index.lock left behind: %v", err)
	}

	whole, err := Status(context.Background(), repo)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, entry := range whole.Entries {
		found[entry.Path] = true
	}
	if !found["a.txt"] || !found["app/keep.txt"] {
		t.Fatalf("repo-root status = %+v", whole.Entries)
	}
}

func TestStatusOutsideGit(t *testing.T) {
	requireGit(t)
	status, err := Status(context.Background(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if status.Git || len(status.Entries) != 0 || status.Entries == nil {
		t.Fatalf("status = %+v; want git false with an empty list", status)
	}
}
