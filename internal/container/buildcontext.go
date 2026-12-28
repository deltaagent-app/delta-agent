package container

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// A devcontainer's Dockerfile is built from a copy of its context, never
// from the project folder itself. The folder is the agents' to write: the
// engine reads a context by path and follows a symlink at its top, so an
// agent that turned the context into a link to the operator's home could
// have the build copy that home into the image its next task runs in. The
// copy is made through an os.Root on each side, which refuses a path that
// leads out of the project or out of the copy, and keeps every symlink a
// symlink: the engine resolves those inside the context, never outside.
//
// In a git checkout the copy holds the files git lists (committed, staged
// and untracked, but not ignored), so build outputs and dependency folders
// stay out of it; elsewhere it holds every file of the context. Either way
// it is capped, and a context that holds the server's own state is refused.

// Context copy limits.
const (
	maxContextFiles = 100_000
	maxContextBytes = 4 << 30
)

// gitListTimeout bounds `git ls-files` on a large checkout.
const gitListTimeout = 2 * time.Minute

// snapshotContext copies b's context, its Dockerfile and that Dockerfile's
// own .dockerignore into dst at their paths in the project. It returns the
// number of files and bytes copied.
func snapshotContext(ctx context.Context, b *baseBuild, dst string, protected []string) (int, int64, error) {
	contextDir := filepath.Join(b.projectDir, filepath.FromSlash(b.context))
	if err := refuseProtected(contextDir, protected); err != nil {
		return 0, 0, err
	}
	src, err := os.OpenRoot(b.projectDir)
	if err != nil {
		return 0, 0, err
	}
	defer src.Close()
	out, err := os.OpenRoot(dst)
	if err != nil {
		return 0, 0, err
	}
	defer out.Close()

	files, err := contextFiles(ctx, src, b.projectDir, b.context)
	if err != nil {
		return 0, 0, err
	}
	files = append(files, b.dockerfile, b.dockerfile+".dockerignore")
	c := copier{src: src, dst: out, seen: map[string]bool{}}
	for _, f := range files {
		if err := c.copy(f); err != nil {
			return c.files, c.bytes, err
		}
	}
	if _, err := out.Stat(filepath.FromSlash(b.dockerfile)); err != nil {
		return c.files, c.bytes, fmt.Errorf("the Dockerfile %s was not copied: %w", b.dockerfile, err)
	}
	return c.files, c.bytes, nil
}

// refuseProtected fails when dir is, or contains, one of the protected
// paths.
func refuseProtected(dir string, protected []string) error {
	real := resolved(dir)
	for _, p := range protected {
		if strings.TrimSpace(p) == "" {
			continue
		}
		if within(resolved(p), real) {
			return fmt.Errorf("the build context %s contains the server's state (%s)", dir, p)
		}
	}
	return nil
}

// resolved is p with its symlinks resolved, as far as they exist.
func resolved(p string) string {
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	if r, err := filepath.EvalSymlinks(filepath.Dir(p)); err == nil {
		return filepath.Join(r, filepath.Base(p))
	}
	return p
}

// within reports whether p is root or below it.
func within(p, root string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// contextFiles lists the context's files, slash-separated and relative to
// the project: from git when the project is a git checkout, else by
// walking the context without following symlinks.
func contextFiles(ctx context.Context, src *os.Root, projectDir, contextRel string) ([]string, error) {
	if files, ok, err := gitFiles(ctx, projectDir, contextRel); ok {
		return files, err
	}
	var files []string
	err := fs.WalkDir(src.FS(), contextRel, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		files = append(files, p)
		if len(files) > maxContextFiles {
			return errTooManyFiles
		}
		return nil
	})
	if errors.Is(err, errTooManyFiles) {
		return nil, fmt.Errorf("the build context %s holds more than %d files; narrow build.context", contextRel, maxContextFiles)
	}
	return files, err
}

var errTooManyFiles = errors.New("too many files")

// gitFiles lists the context through git. ok is false when the project is
// not a git checkout (or git is missing), and the caller walks instead.
func gitFiles(ctx context.Context, projectDir, contextRel string) ([]string, bool, error) {
	out, ok, err := runGit(ctx, projectDir, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", contextRel)
	if !ok || err != nil {
		if err != nil {
			err = fmt.Errorf("list the build context with %w", err)
		}
		return nil, ok, err
	}
	var files []string
	seen := map[string]bool{}
	for _, f := range bytes.Split(out, []byte{0}) {
		name := string(f)
		// --cached lists a path once per conflict stage.
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		files = append(files, name)
		if len(files) > maxContextFiles {
			return nil, true, fmt.Errorf("the build context %s holds more than %d files; narrow build.context", contextRel, maxContextFiles)
		}
	}
	return files, true, nil
}

// copier copies files between two roots.
type copier struct {
	src, dst *os.Root
	seen     map[string]bool
	files    int
	bytes    int64
}

// copy copies one file, symlink or empty folder; a path that has gone, or
// is a device, socket or pipe, is skipped.
func (c *copier) copy(rel string) error {
	rel = path.Clean(rel)
	if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || path.IsAbs(rel) || c.seen[rel] {
		return nil
	}
	c.seen[rel] = true
	name := filepath.FromSlash(rel)
	info, err := c.src.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s: %w", rel, err)
	}
	mode := info.Mode()
	if !mode.IsRegular() && mode&fs.ModeSymlink == 0 {
		// A submodule (a folder git lists as one entry), a device, a
		// socket: not part of a build context Delta Agent copies.
		return nil
	}
	if dir := filepath.Dir(name); dir != "." {
		if err := c.dst.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
	}
	if mode&fs.ModeSymlink != 0 {
		target, err := c.src.Readlink(name)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		if err := c.dst.Symlink(target, name); err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		c.files++
		return nil
	}
	if c.bytes+info.Size() > maxContextBytes {
		return fmt.Errorf("the build context is larger than %d bytes; narrow build.context", int64(maxContextBytes))
	}
	in, err := c.src.OpenFile(name, readFlags, 0)
	if err != nil {
		return fmt.Errorf("%s: %w", rel, err)
	}
	defer in.Close()
	// What was opened is checked, not what was listed: the path may have
	// been replaced in between.
	if st, err := in.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil
	}
	perm := os.FileMode(0o644)
	if mode&0o111 != 0 {
		perm = 0o755
	}
	out, err := c.dst.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return fmt.Errorf("%s: %w", rel, err)
	}
	// A file that grew since it was listed is cut at the remaining cap.
	n, err := io.Copy(out, io.LimitReader(in, maxContextBytes-c.bytes))
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("%s: %w", rel, err)
	}
	c.files++
	c.bytes += n
	return nil
}
