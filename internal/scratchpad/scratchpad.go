// Package scratchpad conservatively removes Claude Code's per-session scratch
// directory after a task is finished. It refuses to remove a directory that a
// live process still uses or that the project's source files reference by name.
package scratchpad

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

var (
	// ErrUnsupported means this build has no conservative process inspection for
	// its operating system. Cleanup is skipped rather than guessed.
	ErrUnsupported = errors.New("scratchpad cleanup is unsupported on this platform")
	// ErrUnsafePath means the expected scratch directory was replaced by a link
	// or another non-directory object.
	ErrUnsafePath = errors.New("scratchpad path is not a plain directory")
	// ErrReferenceScanIncomplete means the repository scan hit a safety bound.
	// The caller must keep the scratchpad because an unseen reference may exist.
	ErrReferenceScanIncomplete = errors.New("scratchpad reference scan was incomplete")
)

// Status describes what happened to one session scratchpad.
type Status string

const (
	StatusCleaned     Status = "cleaned"
	StatusMissing     Status = "missing"
	StatusInUse       Status = "in_use"
	StatusUnsupported Status = "unsupported"
	StatusError       Status = "error"
)

// Request identifies one Claude run and the directories relevant to it.
type Request struct {
	Workdir   string
	RepoPath  string
	SessionID string
	// FirstRunAt is the earliest run that used this agent session. An
	// uninspectable same-user process is ignored only when its start, or an
	// unbroken unrelated ancestor chain, predates this threshold; a zero value
	// keeps the stricter fail-closed behavior.
	FirstRunAt time.Time
}

// Result is the audit record for a cleanup attempt. BytesFreed is the sum of
// regular-file sizes removed (apparent bytes, not filesystem block accounting).
type Result struct {
	Status     Status
	Path       string
	BytesFreed int64
	Processes  []int
	Err        error
}

// Cleaner inspects processes and removes only the exact directory Claude would
// create for Request. Its zero value is not the host default; use DefaultCleaner.
type Cleaner struct {
	TempRoot string
	ProcRoot string
	UID      int
	// SelfPID, when positive, is the cleaner's own process id and is skipped
	// during /proc inspection (the server marks itself non-dumpable).
	SelfPID int
}

// DefaultCleaner targets the local user's /tmp/claude-<uid> tree.
func DefaultCleaner() Cleaner {
	return Cleaner{TempRoot: "/tmp", ProcRoot: "/proc", UID: os.Getuid(), SelfPID: os.Getpid()}
}

// Clean removes a session scratchpad when it is safe to do so. Every refusal is
// represented in Result; only unexpected inspection/removal failures are errors.
func (c Cleaner) Clean(ctx context.Context, req Request) (Result, error) {
	if !supportedPlatform() {
		return Result{Status: StatusUnsupported, Err: ErrUnsupported}, nil
	}
	dir, err := c.directory(req.Workdir, req.SessionID)
	if err != nil {
		return Result{Path: dir, Status: StatusError, Err: err}, nil
	}
	references := func(ctx context.Context) (bool, error) {
		if req.RepoPath == "" {
			return false, nil
		}
		return hasReference(ctx, req.RepoPath, dir)
	}
	return c.clean(ctx, dir, req, references)
}

// clean audits and removes dir. references reports whether the project's
// files name dir; it runs only once dir is known to exist. Every outcome is in
// Result; the error is always nil.
func (c Cleaner) clean(ctx context.Context, dir string, req Request, references func(context.Context) (bool, error)) (Result, error) {
	result := Result{Path: dir}
	info, err := inspectDirectory(dir)
	if errors.Is(err, fs.ErrNotExist) {
		result.Status = StatusMissing
		return result, nil
	}
	if err != nil {
		result.Status, result.Err = StatusError, err
		return result, nil
	}

	referenced, err := references(ctx)
	if err != nil {
		result.Status, result.Err = StatusError, err
		return result, nil
	}
	if referenced {
		result.Status = StatusError
		result.Err = errors.New("scratchpad path is referenced by a project file")
		return result, nil
	}

	pids, err := c.inUseSince(ctx, dir, req.SessionID, req.FirstRunAt)
	if err != nil {
		result.Status, result.Err = StatusError, err
		return result, nil
	}
	if len(pids) > 0 {
		result.Status, result.Processes = StatusInUse, pids
		return result, nil
	}

	parent, err := os.OpenRoot(filepath.Dir(dir))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			result.Status = StatusMissing
			return result, nil
		}
		result.Status, result.Err = StatusError, err
		return result, nil
	}
	defer func() { _ = parent.Close() }()
	wantParent, err := os.Lstat(filepath.Dir(dir))
	if err != nil {
		result.Status, result.Err = StatusError, err
		return result, nil
	}
	gotParent, err := parent.Stat(".")
	if err != nil || !os.SameFile(wantParent, gotParent) {
		if err == nil {
			err = ErrUnsafePath
		}
		result.Status, result.Err = StatusError, err
		return result, nil
	}
	current, err := parent.Lstat(filepath.Base(dir))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			result.Status = StatusMissing
			return result, nil
		}
		result.Status, result.Err = StatusError, err
		return result, nil
	}
	if !os.SameFile(info, current) {
		result.Status, result.Err = StatusError, ErrUnsafePath
		return result, nil
	}

	size, err := directorySize(ctx, dir, info)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			result.Status = StatusMissing
			return result, nil
		}
		result.Status, result.Err = StatusError, err
		return result, nil
	}

	// Check again immediately before deletion. This catches an agent that was
	// still shutting down, a renderer that opened the directory late, or a new
	// process that resumed the session while the size scan was running.
	pids, err = c.inUseSince(ctx, dir, req.SessionID, req.FirstRunAt)
	if err != nil {
		result.Status, result.Err = StatusError, err
		return result, nil
	}
	if len(pids) > 0 {
		result.Status, result.Processes = StatusInUse, pids
		return result, nil
	}
	current, err = parent.Lstat(filepath.Base(dir))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			result.Status = StatusMissing
			return result, nil
		}
		result.Status, result.Err = StatusError, err
		return result, nil
	}
	if !os.SameFile(info, current) {
		result.Status, result.Err = StatusError, ErrUnsafePath
		return result, nil
	}
	if err := ctx.Err(); err != nil {
		result.Status, result.Err = StatusError, err
		return result, nil
	}
	if err := parent.RemoveAll(filepath.Base(dir)); err != nil {
		result.Status, result.Err = StatusError, err
		return result, nil
	}
	result.Status, result.BytesFreed = StatusCleaned, size
	return result, nil
}

// Directory is the exact scratch directory Claude creates for a session that
// runs in workdir as the user c.UID.
func (c Cleaner) Directory(workdir, sessionID string) (string, error) {
	return c.directory(workdir, sessionID)
}

// HasReference reports whether a text file under repo names dir. It fails
// closed: a scan that hits a safety bound is an error, not "no reference".
func HasReference(ctx context.Context, repo, dir string) (bool, error) {
	return hasReference(ctx, repo, dir)
}

func (c Cleaner) directory(workdir, sessionID string) (string, error) {
	sessionID = strings.TrimSpace(sessionID)
	parsed, err := uuid.Parse(sessionID)
	if err != nil || parsed.String() != sessionID {
		return "", fmt.Errorf("invalid Claude session id %q", sessionID)
	}
	workdir = filepath.Clean(workdir)
	if !filepath.IsAbs(workdir) {
		return "", fmt.Errorf("Claude working directory must be absolute: %q", workdir)
	}
	// Claude derives the slug from getcwd(), which resolves symlinks on Linux.
	// Prefer the physical path while it exists; a removed worktree falls back to
	// the path recorded on the run.
	if resolved, err := filepath.EvalSymlinks(workdir); err == nil {
		workdir = resolved
	}
	slug := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			return r
		}
		return '-'
	}, workdir)
	root := c.TempRoot
	if root == "" {
		root = "/tmp"
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", err
	}
	return filepath.Join(root, fmt.Sprintf("claude-%d", c.UID), slug, sessionID), nil
}

// inspectDirectory refuses links at every level of the generated path. A link
// could make RemoveAll follow a path Claude did not own.
func inspectDirectory(dir string) (os.FileInfo, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, ErrUnsafePath
	}
	for path := filepath.Dir(dir); ; path = filepath.Dir(path) {
		parent, err := os.Lstat(path)
		if err != nil {
			return nil, err
		}
		if !parent.IsDir() || parent.Mode()&os.ModeSymlink != 0 {
			return nil, ErrUnsafePath
		}
		if filepath.Dir(path) == path {
			return info, nil
		}
	}
}

func directorySize(ctx context.Context, dir string, want os.FileInfo) (int64, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0, err
	}
	defer func() { _ = root.Close() }()
	got, err := root.Stat(".")
	if err != nil {
		return 0, err
	}
	if !os.SameFile(want, got) {
		return 0, ErrUnsafePath
	}
	var total int64
	err = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.Type()&os.ModeType != 0 {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return total, err
}

const (
	maxReferenceFiles       = 20_000
	maxReferenceTotalBytes  = 64 << 20
	referenceSniffBytes     = 8 << 10
	referenceReadChunkBytes = 32 << 10
)

var referenceSkippedDirs = map[string]bool{
	".git": true, ".delta-agent-artifacts": true, "node_modules": true,
	"vendor": true, "dist": true, "build": true, ".next": true,
	".cache": true, ".venv": true, "venv": true, "__pycache__": true,
}

// hasReference performs a bounded, symlink-safe text scan. It deliberately fails
// closed when a bound is reached: a path hardcoded by an external build script
// is still a live dependency even when no process currently has it open.
func hasReference(ctx context.Context, repo, needle string) (bool, error) {
	return hasReferenceWithLimits(ctx, repo, needle, maxReferenceFiles, maxReferenceTotalBytes)
}

func hasReferenceWithLimits(ctx context.Context, repo, needle string, maxFiles int, maxBytes int64) (bool, error) {
	if needle == "" {
		return false, nil
	}
	root, err := os.OpenRoot(repo)
	if err != nil {
		return false, fmt.Errorf("inspect scratchpad references: %w", err)
	}
	defer func() { _ = root.Close() }()
	files, total := 0, int64(0)
	prefix := make([]byte, referenceSniffBytes)
	buf := make([]byte, referenceReadChunkBytes)
	err = fs.WalkDir(root.FS(), ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			if path != "." && referenceSkippedDirs[entry.Name()] {
				return fs.SkipDir
			}
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			target, err := root.Readlink(path)
			if err == nil && strings.Contains(target, needle) {
				return errReferenceFound
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return nil
		}
		f, err := root.Open(path)
		if err != nil {
			return err
		}
		found, binary, scanned, scanErr := scanReferenceFile(ctx, f, needle, maxBytes-total, prefix, buf)
		_ = f.Close()
		if scanErr != nil {
			return scanErr
		}
		if binary {
			return nil // media and archives do not consume the text scan budget
		}
		files++
		if files > maxFiles {
			return ErrReferenceScanIncomplete
		}
		total += scanned
		if found {
			return errReferenceFound
		}
		return nil
	})
	if errors.Is(err, errReferenceFound) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect scratchpad references: %w", err)
	}
	return false, nil
}

// scanReferenceFile streams text in bounded memory. NUL-containing chunks are
// treated as binary and consume neither the file-count nor byte budget. The
// overlap preserves literal matches split across read boundaries.
func scanReferenceFile(ctx context.Context, f *os.File, needle string, budget int64, prefix, buf []byte) (found, binary bool, scanned int64, err error) {
	n, readErr := io.ReadFull(f, prefix)
	if readErr != nil && !errors.Is(readErr, io.ErrUnexpectedEOF) && !errors.Is(readErr, io.EOF) {
		return false, false, 0, readErr
	}
	if n == 0 {
		return false, false, 0, nil
	}
	chunk := prefix[:n]
	needleBytes := []byte(needle)
	carry := make([]byte, 0, len(needleBytes)-1)
	var pendingErr error
	for {
		if err := ctx.Err(); err != nil {
			return false, false, scanned, err
		}
		if bytes.IndexByte(chunk, 0) >= 0 {
			return false, true, 0, nil
		}
		if bytes.Contains(chunk, needleBytes) || crossesReferenceBoundary(carry, chunk, needleBytes) {
			return true, false, scanned, nil
		}
		scanned += int64(len(chunk))
		if scanned > budget {
			return false, false, scanned, ErrReferenceScanIncomplete
		}
		if pendingErr != nil {
			return false, false, scanned, pendingErr
		}
		overlap := len(needleBytes) - 1
		if overlap > len(chunk) {
			overlap = len(chunk)
		}
		carry = append(carry[:0], chunk[len(chunk)-overlap:]...)
		n, readErr = f.Read(buf)
		if n > 0 {
			chunk = buf[:n]
			if readErr != nil && !errors.Is(readErr, io.EOF) {
				pendingErr = readErr
			}
			continue
		}
		if errors.Is(readErr, io.EOF) {
			return false, false, scanned, nil
		}
		if readErr != nil {
			return false, false, scanned, readErr
		}
		return false, false, scanned, io.ErrNoProgress
	}
}

func crossesReferenceBoundary(carry, chunk, needle []byte) bool {
	if len(carry) == 0 || len(needle) < 2 {
		return false
	}
	overlap := len(needle) - 1
	if overlap > len(chunk) {
		overlap = len(chunk)
	}
	bridge := make([]byte, 0, len(carry)+overlap)
	bridge = append(bridge, carry...)
	bridge = append(bridge, chunk[:overlap]...)
	return bytes.Contains(bridge, needle)
}

var errReferenceFound = errors.New("scratchpad reference found")
