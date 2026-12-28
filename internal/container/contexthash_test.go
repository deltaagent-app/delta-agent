//go:build unix

package container

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// In a git checkout, a changed, added or removed file the build sees makes
// a new base image; touching a file, or changing one git ignores, does
// not.
func TestContextFingerprintGit(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		".devcontainer/devcontainer.json": `{"build": {"dockerfile": "Dockerfile", "context": ".."}}`,
		".devcontainer/Dockerfile":        "FROM golang:1.23\nCOPY go.mod /src/\n",
		".gitignore":                      "build/\n",
		"go.mod":                          "module x\n",
		"tools/gen.sh":                    "#!/bin/sh\n",
	})
	gitRepo(t, dir)
	ctx := context.Background()
	base := func() string {
		t.Helper()
		plan, err := ResolveImage(ctx, ImageRequest{ProjectDir: dir})
		if err != nil {
			t.Fatal(err)
		}
		return plan.Base
	}
	first := base()

	// Touched only: git's stat cache is stale, the content is not.
	later := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(dir, "go.mod"), later, later); err != nil {
		t.Fatal(err)
	}
	if got := base(); got != first {
		t.Errorf("touching go.mod changed the base: %s -> %s", first, got)
	}
	write(t, dir, map[string]string{"build/out.bin": "ignored"})
	if got := base(); got != first {
		t.Errorf("an ignored file changed the base")
	}

	seen := map[string]bool{first: true}
	for name, change := range map[string]func(){
		"edited":     func() { write(t, dir, map[string]string{"go.mod": "module x\n\ngo 1.23\n"}) },
		"untracked":  func() { write(t, dir, map[string]string{"new.go": "package x\n"}) },
		"removed":    func() { os.Remove(filepath.Join(dir, "tools/gen.sh")) },
		"executable": func() { os.Chmod(filepath.Join(dir, "go.mod"), 0o755) },
	} {
		change()
		got := base()
		if seen[got] {
			t.Errorf("a %s file kept the base tag %s", name, got)
		}
		seen[got] = true
	}
}

// Outside git, a file's size or modification time counts.
func TestContextFingerprintWalk(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, map[string]string{
		".devcontainer/devcontainer.json": `{"build": {"dockerfile": "Dockerfile", "context": "."}}`,
		".devcontainer/Dockerfile":        "FROM debian\nCOPY . /src\n",
		".devcontainer/setup.sh":          "echo 1\n",
	})
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	first, err := contextFingerprint(context.Background(), root, dir, ".devcontainer")
	if err != nil {
		t.Fatal(err)
	}
	again, _ := contextFingerprint(context.Background(), root, dir, ".devcontainer")
	if first != again {
		t.Error("the fingerprint changed by itself")
	}
	write(t, dir, map[string]string{".devcontainer/setup.sh": "echo 2 and more\n"})
	if changed, _ := contextFingerprint(context.Background(), root, dir, ".devcontainer"); changed == first {
		t.Error("an edited file kept the fingerprint")
	}
}
