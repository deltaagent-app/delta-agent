// Package sampleproject holds the practice repository Delta Agent creates for
// someone trying it out: a small shop in Python with no
// dependencies, one failing test and a TODO whose rules are not decided. Its
// suggested briefs (web/src/lib/sampleBriefs.ts) name these files, and with
// them a first task shows a dialog, a diff to review, a worktree to merge and
// an artifact without touching anyone's own code.
//
// The package only writes files. The orchestrator commits them and creates
// the project. Stdlib only.
package sampleproject

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Folder is the folder in the data directory that holds sample projects.
const Folder = "samples"

// Name is the sample's folder name; a second sample gets "-2", and so on.
const Name = "sample-shop"

// maxSamples bounds the search for a free folder name.
const maxSamples = 99

//go:embed all:repo
var files embed.FS

// FreeDir returns the first folder in parent, named Name or Name-N, that does
// not exist yet.
func FreeDir(parent string) (string, error) {
	for n := 1; n <= maxSamples; n++ {
		name := Name
		if n > 1 {
			name += "-" + strconv.Itoa(n)
		}
		dir := filepath.Join(parent, name)
		if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
			return dir, nil
		} else if err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("%s already holds %d sample projects; delete the ones you no longer use", parent, maxSamples)
}

// Write creates dir, which must not exist yet, and copies the sample into it.
// A failed copy removes the folder it created.
func Write(dir string) error {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	if err := copyTree(dir); err != nil {
		_ = os.RemoveAll(dir)
		return err
	}
	return nil
}

func copyTree(dir string) error {
	root, err := fs.Sub(files, "repo")
	if err != nil {
		return err
	}
	return fs.WalkDir(root, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == "." {
			return err
		}
		if skip(d) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		dest := filepath.Join(dir, filepath.FromSlash(path))
		if d.IsDir() {
			return os.Mkdir(dest, 0o755)
		}
		data, err := fs.ReadFile(root, path)
		if err != nil {
			return err
		}
		return os.WriteFile(dest, data, 0o644)
	})
}

// Files lists the sample's files, slash-separated and relative to its root.
func Files() []string {
	var out []string
	root, _ := fs.Sub(files, "repo")
	_ = fs.WalkDir(root, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if skip(d) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.IsDir() {
			out = append(out, path)
		}
		return nil
	})
	return out
}

// skip leaves out Python's bytecode caches: running the sample's tests in
// this source tree writes them, and go:embed all: would carry them along.
func skip(d fs.DirEntry) bool {
	name := d.Name()
	return name == "__pycache__" || strings.HasSuffix(name, ".pyc")
}
