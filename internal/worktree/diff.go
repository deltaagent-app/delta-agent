package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
)

const (
	// maxPatchBytes bounds the unified patch returned to the UI. Deep reviews
	// of very large changes should use the worktree directly.
	maxPatchBytes = 2 << 20
	// maxDiffFiles bounds the file list defensively.
	maxDiffFiles = 2000
	// maxUntrackedSize is the largest untracked file inlined into the patch.
	// Larger files are listed without content.
	maxUntrackedSize = 1 << 20
	// binarySniffBytes is how much of an untracked file is inspected for NUL.
	binarySniffBytes = 8000
)

// Diff reviews the worktree against baseCommit. Tracked changes come from
// `git diff <base>`; untracked files are listed and synthesized as new-file
// diffs. It never writes to the worktree.
func (m *Manager) Diff(ctx context.Context, repo, worktreePath, baseCommit string) (*model.DiffResult, error) {
	return m.diff(ctx, worktreePath, baseCommit, false)
}

// DiffSummary reads file metadata and line counts without constructing a patch.
func (m *Manager) DiffSummary(ctx context.Context, worktreePath, baseCommit string) (*model.DiffResult, error) {
	return m.diff(ctx, worktreePath, baseCommit, true)
}

func (m *Manager) diff(ctx context.Context, worktreePath, baseCommit string, summary bool) (*model.DiffResult, error) {
	if strings.TrimSpace(worktreePath) == "" {
		return nil, errors.New("worktree: path is required")
	}
	if strings.TrimSpace(baseCommit) == "" {
		return nil, errors.New("worktree: base commit is required")
	}
	exists, err := ExistsChecked(worktreePath)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, fmt.Errorf("%w: %s", os.ErrNotExist, worktreePath)
	}

	run := func(args ...string) (string, error) {
		if summary {
			return gitEnv(ctx, worktreePath, []string{"GIT_NO_LAZY_FETCH=1"}, append([]string{"--no-optional-locks"}, args...)...)
		}
		return git(ctx, worktreePath, args...)
	}
	branchOut, err := run("rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("worktree: resolve branch: %w", err)
	}

	var patchOut string
	if !summary {
		patchOut, err = run("diff", "--no-color", "--no-ext-diff", baseCommit, "--")
		if err != nil {
			return nil, fmt.Errorf("worktree: diff: %w", err)
		}
	}
	statusOut, err := run("diff", "--name-status", baseCommit, "--")
	if err != nil {
		return nil, fmt.Errorf("worktree: diff names: %w", err)
	}
	numstatOut, err := run("diff", "--numstat", baseCommit, "--")
	if err != nil {
		return nil, fmt.Errorf("worktree: diff stats: %w", err)
	}
	untrackedOut, err := run("ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, fmt.Errorf("worktree: list untracked: %w", err)
	}

	entries := parseNameStatus(statusOut)
	stats := parseNumStat(numstatOut)
	files := make([]model.DiffFile, 0, len(entries)+4)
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
	extraPaths := extraStatPaths(entries, stats)
	for _, path := range extraPaths {
		if len(files) >= maxDiffFiles {
			break
		}
		st := stats[path]
		files = append(files, model.DiffFile{
			Path: path, Status: "modified",
			Additions: st.adds, Deletions: st.dels, Binary: st.binary,
		})
	}

	patch := patchOut
	untrackedPaths := splitNUL(untrackedOut)
	for _, path := range untrackedPaths {
		if len(files) >= maxDiffFiles {
			break
		}
		f := untrackedFile(worktreePath, path, summary)
		files = append(files, f.file)
		if f.patch != "" {
			if len(patch)+len(f.patch) > maxPatchBytes {
				continue
			}
			if patch != "" && !strings.HasSuffix(patch, "\n") {
				patch += "\n"
			}
			patch += f.patch
		}
	}
	if len(patch) > maxPatchBytes {
		patch = patch[:maxPatchBytes]
	}

	if files == nil {
		files = []model.DiffFile{}
	}
	return &model.DiffResult{
		Mode:         model.DiffModeWorktree,
		BaseCommit:   baseCommit,
		Branch:       trimNL(strings.TrimSpace(branchOut)),
		WorktreePath: worktreePath,
		Files:        files,
		Patch:        patch,
		Truncated:    len(entries)+len(extraPaths)+len(untrackedPaths) > maxDiffFiles,
	}, nil
}

type nameStatusEntry struct {
	code byte
	path string
}

// parseNameStatus parses `git diff --name-status`. Rename/copy entries carry the
// old path first; the final field is the path that exists now.
func parseNameStatus(out string) []nameStatusEntry {
	entries := make([]nameStatusEntry, 0)
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 2 || fields[0] == "" {
			continue
		}
		entries = append(entries, nameStatusEntry{
			code: fields[0][0],
			path: fields[len(fields)-1],
		})
	}
	return entries
}

func statusName(code byte) string {
	switch code {
	case 'A':
		return "added"
	case 'D':
		return "deleted"
	case 'R':
		return "renamed"
	case 'C':
		return "copied"
	case 'T':
		return "typechange"
	case 'U':
		return "conflicted"
	default:
		return "modified"
	}
}

type numStat struct {
	adds   int
	dels   int
	binary bool
}

// parseNumStat parses `git diff --numstat`. Binary files report "-" for both
// counts, and renames use "old => new" (possibly with a shared brace prefix).
func parseNumStat(out string) map[string]numStat {
	stats := make(map[string]numStat)
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 3 {
			continue
		}
		path := normalizeDiffPath(fields[len(fields)-1])
		st := numStat{}
		if fields[0] == "-" || fields[1] == "-" {
			st.binary = true
		} else {
			st.adds = atoi(fields[0])
			st.dels = atoi(fields[1])
		}
		stats[path] = st
	}
	return stats
}

// extraStatPaths returns numstat paths that had no name-status entry, sorted so
// the file list stays deterministic.
func extraStatPaths(entries []nameStatusEntry, stats map[string]numStat) []string {
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		seen[e.path] = true
	}
	extra := make([]string, 0)
	for path := range stats {
		if !seen[path] {
			extra = append(extra, path)
		}
	}
	sort.Strings(extra)
	return extra
}

// normalizeDiffPath turns git's rename notation into the destination path.
func normalizeDiffPath(p string) string {
	if open := strings.LastIndex(p, "{"); open >= 0 {
		if closeRel := strings.Index(p[open:], "}"); closeRel >= 0 {
			closeIdx := open + closeRel
			inner := p[open+1 : closeIdx]
			if i := strings.Index(inner, " => "); i >= 0 {
				return p[:open] + inner[i+4:] + p[closeIdx+1:]
			}
		}
	}
	if i := strings.Index(p, " => "); i >= 0 {
		return p[i+4:]
	}
	return p
}

func atoi(s string) int {
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return n
		}
		n = n*10 + int(r-'0')
	}
	return n
}

func splitNUL(s string) []string {
	parts := strings.Split(s, "\x00")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

type untracked struct {
	file  model.DiffFile
	patch string
}

// untrackedFile describes one untracked path. Binary, non-regular (symlinks
// included) or oversized files are listed without a synthesized patch. A
// symlink is never followed: its target can be outside the worktree and
// inlining it would leak arbitrary file content into the review patch.
func untrackedFile(root, path string, summary bool) untracked {
	f := model.DiffFile{Path: path, Status: "untracked"}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return untracked{file: f}
	}
	defer dir.Close()
	name := filepath.FromSlash(path)
	info, err := dir.Lstat(name)
	if err != nil {
		return untracked{file: f}
	}
	if !info.Mode().IsRegular() {
		f.Binary = true
		return untracked{file: f}
	}
	if info.Size() > maxUntrackedSize {
		// Too large to inline safely; surface it as a binary-style entry with no
		// patch content (see DiffFile.Binary in docs/contracts/api.md).
		f.Binary = true
		return untracked{file: f}
	}
	data, ok := readSame(dir, name, info)
	if !ok {
		return untracked{file: f}
	}
	sniff := data
	if len(sniff) > binarySniffBytes {
		sniff = sniff[:binarySniffBytes]
	}
	if bytes.IndexByte(sniff, 0) >= 0 {
		f.Binary = true
		return untracked{file: f}
	}
	f.Additions = countLines(data)
	if summary {
		return untracked{file: f}
	}
	return untracked{file: f, patch: synthesizeNewFile(path, data)}
}

// readSame reads name in dir while it is still the file info describes: an
// agent working there can put a link in its place after the check.
func readSame(dir *os.Root, name string, info os.FileInfo) ([]byte, bool) {
	file, err := dir.Open(name)
	if err != nil {
		return nil, false
	}
	defer file.Close()
	if opened, err := file.Stat(); err != nil || !os.SameFile(info, opened) {
		return nil, false
	}
	data, err := io.ReadAll(io.LimitReader(file, maxUntrackedSize))
	return data, err == nil
}

func countLines(data []byte) int {
	if len(data) == 0 {
		return 0
	}
	n := 0
	for _, b := range data {
		if b == '\n' {
			n++
		}
	}
	if data[len(data)-1] != '\n' {
		n++
	}
	return n
}

// synthesizeNewFile renders an untracked text file as a unified new-file diff.
func synthesizeNewFile(path string, data []byte) string {
	var b strings.Builder
	fmt.Fprintf(&b, "diff --git a/%s b/%s\nnew file mode 100644\n--- /dev/null\n+++ b/%s\n", path, path, path)
	lines := []string{}
	if len(data) > 0 {
		lines = strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
	fmt.Fprintf(&b, "@@ -0,0 +1,%d @@\n", len(lines))
	for _, line := range lines {
		b.WriteByte('+')
		b.WriteString(line)
		b.WriteByte('\n')
	}
	return b.String()
}
