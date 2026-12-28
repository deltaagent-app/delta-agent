package worktree

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestCommittedFilesComeFromTheCommitOnly(t *testing.T) {
	ctx := t.Context()
	outside := filepath.Join(t.TempDir(), "outside.md")
	if err := os.WriteFile(outside, []byte("outside-canary"), 0o600); err != nil {
		t.Fatal(err)
	}
	repo := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		path := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) {
		t.Helper()
		if _, err := git(ctx, repo, append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...); err != nil {
			t.Fatal(err)
		}
	}
	run("init", "-q")
	if _, err := CommittedEntries(ctx, repo); !errors.Is(err, ErrNotRepository) {
		t.Fatalf("a repository without a commit: %v", err)
	}
	write("README.md", "# "+strings.Repeat("a", 100))
	write("a b\nc.txt", "odd name")
	write("app/go.mod", "module app")
	if err := os.Symlink(outside, filepath.Join(repo, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	run("add", "-A")
	run("commit", "-q", "-m", "one")
	write("README.md", "uncommitted")
	write("NEW.md", "uncommitted")

	entries, err := CommittedEntries(ctx, repo)
	if err != nil {
		t.Fatal(err)
	}
	at := func(name string) CommittedEntry {
		t.Helper()
		i := slices.IndexFunc(entries, func(e CommittedEntry) bool { return e.Name == name })
		if i < 0 {
			t.Fatalf("no %q in %+v", name, entries)
		}
		return entries[i]
	}
	if len(entries) != 4 || !at("app").Dir || at("app").Regular || !at("a b\nc.txt").Regular || at("README.md").Size != 102 {
		t.Fatalf("entries %+v", entries)
	}
	if data, more, err := CommittedFile(ctx, repo, at("README.md"), 200); err != nil || more || len(data) != 102 {
		t.Fatalf("whole: %q, %v, %v", data, more, err)
	}
	if data, more, err := CommittedFile(ctx, repo, at("README.md"), 5); err != nil || !more || string(data) != "# aaa" {
		t.Fatalf("cut: %q, %v, %v", data, more, err)
	}
	link := at("AGENTS.md")
	if data, _, err := CommittedFile(ctx, repo, link, 200); link.Regular || link.Dir || err == nil || len(data) > 0 {
		t.Fatalf("a link: %+v, %q, %v", link, data, err)
	}

	// A project can be a folder of a repository: only that folder is read.
	entries, err = CommittedEntries(ctx, filepath.Join(repo, "app"))
	if err != nil || len(entries) != 1 || entries[0].Name != "go.mod" {
		t.Fatalf("a folder: %+v, %v", entries, err)
	}
	if _, err := CommittedEntries(ctx, t.TempDir()); !errors.Is(err, ErrNotRepository) {
		t.Fatalf("no repository: %v", err)
	}
}
