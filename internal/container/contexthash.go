package container

import (
	"bytes"
	"context"
	"crypto/sha1" //nolint:gosec // git's own object ids, not a security hash
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"deltaagent.app/delta-agent/internal/gitguard"
)

// A devcontainer's Dockerfile build is named by what goes into it, so a
// change to a file it copies in makes a new image without a manual
// rebuild. In a git checkout the fingerprint is git's own record of the
// context (`git ls-files -s`: each tracked file's mode and blob id), with
// the files the working tree has changed or added since (modified and
// untracked, not ignored) hashed as git would hash them: a file that was
// only touched keeps its id, and the fingerprint costs one git call and a
// read of the changed files. Outside git it is each file's path, size and
// modification time. Either way it covers the files the build's context
// copy holds (buildcontext.go).

// fingerprintReadLimit is the largest changed file whose content is
// hashed; a larger one counts by size and modification time.
const fingerprintReadLimit = 8 << 20

// contextFingerprint fingerprints the build context contextRel of the
// project at projectDir, read through root.
func contextFingerprint(ctx context.Context, root *os.Root, projectDir, contextRel string) (string, error) {
	fp, ok, err := gitFingerprint(ctx, root, projectDir, contextRel)
	if ok || err != nil {
		return fp, err
	}
	return walkFingerprint(root, contextRel)
}

// gitFingerprint is the git form; ok is false outside a git checkout.
func gitFingerprint(ctx context.Context, root *os.Root, projectDir, contextRel string) (string, bool, error) {
	staged, ok, err := runGit(ctx, projectDir, "ls-files", "-s", "-z", "--", contextRel)
	if !ok || err != nil {
		return "", ok, err
	}
	changed, _, err := runGit(ctx, projectDir, "ls-files", "-z", "-m", "-o", "--exclude-standard", "--", contextRel)
	if err != nil {
		return "", true, err
	}
	entries := map[string]string{}
	objectLen := 0
	for _, rec := range bytes.Split(staged, []byte{0}) {
		// <mode> SP <object> SP <stage> TAB <path>
		meta, name, ok := bytes.Cut(rec, []byte{'\t'})
		if !ok {
			continue
		}
		fields := strings.Fields(string(meta))
		if len(fields) != 3 {
			continue
		}
		objectLen = len(fields[1])
		entries[string(name)] = fields[0] + " " + fields[1]
		if len(entries) > maxContextFiles {
			return "", true, fmt.Errorf("the build context %s holds more than %d files; narrow its context", contextRel, maxContextFiles)
		}
	}
	newHash := func() hash.Hash { return sha256.New() }
	if objectLen == 40 {
		newHash = sha1.New
	}
	for _, rec := range bytes.Split(changed, []byte{0}) {
		name := string(rec)
		if name == "" {
			continue
		}
		state, err := worktreeState(root, name, newHash)
		if err != nil {
			return "", true, err
		}
		entries[name] = state
		if len(entries) > maxContextFiles {
			return "", true, fmt.Errorf("the build context %s holds more than %d files; narrow its context", contextRel, maxContextFiles)
		}
	}
	return hashEntries(entries), true, nil
}

// worktreeState describes one changed or untracked file as git would
// record it: its mode and blob id.
func worktreeState(root *os.Root, name string, newHash func() hash.Hash) (string, error) {
	local := filepath.FromSlash(name)
	info, err := root.Lstat(local)
	if errors.Is(err, fs.ErrNotExist) {
		return "deleted", nil
	}
	if err != nil {
		return "", fmt.Errorf("%s: %w", name, err)
	}
	mode := info.Mode()
	switch {
	case mode&fs.ModeSymlink != 0:
		target, err := root.Readlink(local)
		if err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
		return "120000 " + blobID(newHash, []byte(target)), nil
	case mode.IsRegular():
		gitMode := "100644"
		if mode&0o111 != 0 {
			gitMode = "100755"
		}
		if info.Size() > fingerprintReadLimit {
			return fmt.Sprintf("%s size %d mtime %d", gitMode, info.Size(), info.ModTime().UnixNano()), nil
		}
		data, err := root.ReadFile(local)
		if err != nil {
			return "", fmt.Errorf("%s: %w", name, err)
		}
		return gitMode + " " + blobID(newHash, data), nil
	default:
		return "other " + mode.Type().String(), nil
	}
}

// blobID is git's object id of a blob holding data.
func blobID(newHash func() hash.Hash, data []byte) string {
	h := newHash()
	fmt.Fprintf(h, "blob %d\x00", len(data))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

// walkFingerprint is the form outside git: each file's path, type, size
// and modification time, without reading it.
func walkFingerprint(root *os.Root, contextRel string) (string, error) {
	entries := map[string]string{}
	err := fs.WalkDir(root.FS(), contextRel, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		entries[p] = fmt.Sprintf("%s %d %d", info.Mode().String(), info.Size(), info.ModTime().UnixNano())
		if len(entries) > maxContextFiles {
			return errTooManyFiles
		}
		return nil
	})
	if errors.Is(err, errTooManyFiles) {
		return "", fmt.Errorf("the build context %s holds more than %d files; narrow its context", contextRel, maxContextFiles)
	}
	if err != nil {
		return "", fmt.Errorf("read the build context %s: %w", contextRel, err)
	}
	return hashEntries(entries), nil
}

// hashEntries hashes path -> state in path order.
func hashEntries(entries map[string]string) string {
	names := make([]string, 0, len(entries))
	for n := range entries {
		names = append(names, n)
	}
	sort.Strings(names)
	h := sha256.New()
	for _, n := range names {
		io.WriteString(h, n)
		h.Write([]byte{0})
		io.WriteString(h, entries[n])
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// runGit runs git in dir, never prompting, paging or taking the index
// lock. ok is false when dir is not a git checkout or git is missing.
func runGit(ctx context.Context, dir string, args ...string) ([]byte, bool, error) {
	if _, err := exec.LookPath("git"); err != nil {
		return nil, false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, gitListTimeout)
	defer cancel()
	cmd, err := gitguard.Command(ctx, dir, args...)
	if err != nil {
		return nil, true, err
	}
	cmd.Env = append(cmd.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_PAGER=cat", "GIT_OPTIONAL_LOCKS=0")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && strings.Contains(stderr.String(), "not a git repository") {
			return nil, false, nil
		}
		return nil, true, fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return stdout.Bytes(), true, nil
}
