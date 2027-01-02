//go:build unix

package gitguard

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// look is the Look at run_1, which works in dir.
func look(t *testing.T, s *Store, dir string) Look {
	t.Helper()
	l, err := s.Look(t.Context(), "run_1", dir)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func started(t *testing.T, s *Store, dir string) {
	t.Helper()
	if _, err := s.Isolate(t.Context(), dir); err != nil {
		t.Fatal(err)
	}
	if err := s.Started(t.Context(), "run_1", dir); err != nil {
		t.Fatal(err)
	}
}

func (l Look) clean() bool { return len(l.Replaced) == 0 && len(l.Programs) == 0 && !l.Moved }

// A container loses its read-only mount when config is another file, so
// dropping a branch's settings keeps the one that is there.
func TestDropBranchConfigKeepsTheFile(t *testing.T) {
	repo, tree, s := testRepo(t)
	config := filepath.Join(repo, ".git", "config")
	run(t, repo, "config", "branch.gone.description", strings.Repeat("x", 300))
	run(t, repo, "config", "branch.kept.description", "x")
	started(t, s, tree)
	before := identity(config)
	if err := DropBranchConfig(t.Context(), repo, "gone"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(config)
	if err != nil || strings.Contains(string(b), "gone") || !strings.HasSuffix(string(b), "description = x\n") {
		t.Fatalf("config = %q, %v", b, err)
	}
	if got := identity(config); got == "" || got != before {
		t.Errorf("config was %s and is %s: it was replaced", before, got)
	}
	if l := look(t, s, tree); !l.clean() {
		t.Errorf("look = %+v, want nothing", l)
	}
}

// The agent user's git can leave a config that only it may write.
func TestDropBranchConfigOfAReadOnlyFile(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root writes every file")
	}
	repo, tree, s := testRepo(t)
	config := filepath.Join(repo, ".git", "config")
	run(t, repo, "config", "branch.gone.description", "x")
	if _, err := s.Isolate(t.Context(), tree); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(config, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := DropBranchConfig(t.Context(), repo, "gone"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(config)
	info, statErr := os.Stat(config)
	if err != nil || statErr != nil || strings.Contains(string(b), "gone") || info.Mode().Perm() != 0o444 {
		t.Fatalf("config = %s %v, %v %v", b, info.Mode(), err, statErr)
	}
	if exists(config + ".lock") {
		t.Error("the lock is still there")
	}
}

func TestLookFindsAReplacedFile(t *testing.T) {
	repo, tree, s := testRepo(t)
	config := filepath.Join(repo, ".git", "config")
	started(t, s, tree)
	if l := look(t, s, tree); !l.clean() {
		t.Fatalf("look at the start = %+v, want nothing", l)
	}
	// An editor that writes the file in place leaves the mount.
	f, err := os.OpenFile(config, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("# mine\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if l := look(t, s, tree); !l.clean() {
		t.Fatalf("look after a change in place = %+v, want nothing", l)
	}
	// Twice, as push -u does: the second file may get the inode of the first.
	run(t, repo, "config", "user.name", "b")
	run(t, repo, "config", "user.name", "c")
	if l := look(t, s, tree); !slices.Equal(l.Replaced, []string{config}) || len(l.Programs) > 0 || l.Moved {
		t.Fatalf("look after git config = %+v, want %s replaced", l, config)
	}
	// The record outlives the server.
	again, err := Open(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	if l := look(t, again, tree); len(l.Replaced) != 1 {
		t.Errorf("look after a restart = %+v", l)
	}
	// The next container mounts the new file.
	started(t, s, tree)
	if l := look(t, s, tree); !l.clean() {
		t.Errorf("look in the next run = %+v, want nothing", l)
	}
	run(t, repo, "config", "user.name", "d")
	s.Ended("run_1")
	if l := look(t, s, tree); !l.clean() {
		t.Errorf("look after the run = %+v, want nothing", l)
	}
}

func TestLookFindsPrograms(t *testing.T) {
	repo, tree, s := testRepo(t)
	run(t, repo, "config", "diff.mine.textconv", "/usr/bin/true")
	started(t, s, tree)
	prog, marker := script(t)
	run(t, repo, "config", "core.fsmonitor", prog)
	run(t, repo, "config", "filter.a\tb.clean", prog)
	run(t, repo, "config", "core.abbrev", "12")
	if l := look(t, s, tree); !slices.Equal(l.Programs, []string{"core.fsmonitor", "filter.a b.clean"}) || l.Moved {
		t.Fatalf("look = %+v", l)
	}
	if exists(marker) {
		t.Error("looking ran the program")
	}
	// The person deletes the record to accept the configuration.
	if err := os.Remove(registry.sharedAt(filepath.Join(repo, ".git")).file()); err != nil {
		t.Fatal(err)
	}
	if l := look(t, s, tree); len(l.Programs) > 0 {
		t.Errorf("look after it was accepted = %+v", l)
	}
}

// A commondir file in .git leads a person's Git to another configuration.
func TestLookFindsAnotherRepository(t *testing.T) {
	repo, tree, s := testRepo(t)
	started(t, s, tree)
	link := filepath.Join(repo, ".git", "commondir")
	write(t, link, t.TempDir()+"\n", 0o644)
	if l := look(t, s, tree); !l.Moved {
		t.Errorf("look = %+v, want it moved", l)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if l := look(t, s, tree); !l.clean() {
		t.Errorf("look afterwards = %+v, want nothing", l)
	}
}

func TestLookWithoutAnIsolatedAgent(t *testing.T) {
	repo, tree, s := testRepo(t)
	if err := s.Started(t.Context(), "run_1", tree); err != nil {
		t.Fatal(err)
	}
	prog, _ := script(t)
	run(t, repo, "config", "core.fsmonitor", prog)
	if l := look(t, s, tree); !l.clean() {
		t.Errorf("look = %+v, want nothing", l)
	}
}
