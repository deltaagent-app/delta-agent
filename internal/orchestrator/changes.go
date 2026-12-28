package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/worktree"
)

// snapshotDiff diffs a shared checkout against the task's start snapshot. It
// reads everything it needs from the store before calling git, so the single
// database connection is never held across a git command.
func (o *Orchestrator) snapshotDiff(ctx context.Context, task model.Task, runs []model.Run, summary bool) (*model.DiffResult, error) {
	base, since := snapshotBase(runs)
	if base == "" && task.RunnerID != "" {
		return nil, fmt.Errorf("%w: task %s started without a snapshot of its checkout on its runner "+
			"(%s may not be a git checkout there)", ErrNotFound, task.ID, task.RepoPath)
	}
	if base == "" {
		if _, err := worktree.Toplevel(ctx, task.RepoPath); errors.Is(err, worktree.ErrNotRepository) {
			return nil, fmt.Errorf("%w: %s is not a git checkout, so this task's changes cannot be shown",
				worktree.ErrNotRepository, task.RepoPath)
		}
		return nil, fmt.Errorf("%w: task %s started without a snapshot of its checkout "+
			"(it predates the Changes view, or the snapshot failed; see the server log)", ErrNotFound, task.ID)
	}
	sctx, cancel := context.WithTimeout(ctx, snapshotTimeout)
	defer cancel()
	var (
		diff *model.DiffResult
		err  error
	)
	if task.RunnerID != "" {
		diff, err = o.runnerDiff(sctx, task, runnerapi.DiffRequest{Kind: runnerapi.DiffSnapshot, BaseTree: base, Summary: summary})
	} else if summary {
		diff, err = worktree.SnapshotDiffSummary(sctx, task.RepoPath, base)
	} else {
		diff, err = worktree.SnapshotDiff(sctx, task.RepoPath, base)
	}
	if err != nil {
		switch {
		case errors.Is(err, worktree.ErrSnapshotMissing):
			return nil, fmt.Errorf("%w: the start snapshot %s is no longer in the repository "+
				"(git gc prunes unreferenced objects after about two weeks)", ErrNotFound, shortHash(base))
		case errors.Is(err, worktree.ErrNotRepository):
			return nil, fmt.Errorf("%w: %s is no longer a git checkout", worktree.ErrNotRepository, task.RepoPath)
		}
		return nil, err
	}
	if !since.IsZero() {
		at := since
		diff.BaseAt = &at
	}
	if !summary {
		o.markTouched(ctx, task, diff)
	}
	return diff, nil
}

// snapshotBase is the task's snapshot tree and when it was taken: the start of
// the earliest run that carries it.
func snapshotBase(runs []model.Run) (tree string, at time.Time) {
	for i := len(runs) - 1; i >= 0; i-- {
		if runs[i].BaseTree != "" {
			tree = runs[i].BaseTree
			break
		}
	}
	if tree == "" {
		return "", time.Time{}
	}
	for _, run := range runs {
		if run.BaseTree == tree {
			return tree, run.StartedAt
		}
	}
	return tree, time.Time{}
}

func shortHash(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

// fileTools are the tool names, lowercased, whose calls write files: Claude's
// Edit/Write/MultiEdit/NotebookEdit, OpenCode's edit/write/multiedit/patch and
// Codex's apply_patch. Shell commands can write files too, but cannot be
// attributed from their input, so they are left out.
var fileTools = []string{"edit", "write", "multiedit", "notebookedit", "patch", "apply_patch"}

const (
	// touchedContentBytes caps how much of one tool input is read. A path key
	// comes first in every adapter's input; a long multi-file patch beyond the
	// cap loses only its later file headers.
	touchedContentBytes = 256 << 10
	// touchedRowLimit caps the tool calls read for one diff.
	touchedRowLimit = 5000
)

var (
	toolPathKey = regexp.MustCompile(`"(?:file_path|filePath|notebook_path|path)"\s*:\s*"((?:[^"\\]|\\.)*)"`)
	// Patch headers of the apply_patch format. Inside a JSON string a newline
	// is the two characters \n, so a path stops at a backslash as well.
	toolPatchFile = regexp.MustCompile(`\*\*\* (?:Add File|Update File|Delete File|Move to): ([^\n\r\\"]+)`)
)

// markTouched flags the diff files that the task's own file tool calls named.
// It is best effort: a failed read leaves the diff unattributed.
func (o *Orchestrator) markTouched(ctx context.Context, task model.Task, diff *model.DiffResult) {
	if len(diff.Files) == 0 {
		return
	}
	calls, err := o.st.TaskToolInputs(ctx, task.ID, fileTools, touchedContentBytes, touchedRowLimit)
	if err != nil {
		o.log.Debug("diff: read tool calls", "task", task.ID, "err", err)
		return
	}
	touched := touchedPaths(calls, diff.WorktreePath, task.RepoPath)
	for i := range diff.Files {
		if touched[diff.Files[i].Path] {
			diff.Files[i].Touched = true
		}
	}
	diff.Attributed = true
}

// touchedPaths extracts the paths file tool calls named, relative to the
// repository root. Relative tool paths are taken from the agent's working
// directory (the task's repo path); paths outside the root are dropped.
func touchedPaths(calls []model.Message, root, cwd string) map[string]bool {
	out := make(map[string]bool)
	roots := uniqueDirs(root)
	cwds := uniqueDirs(cwd)
	add := func(raw string) {
		p := strings.TrimSpace(raw)
		if p == "" {
			return
		}
		if rel, ok := relativeTo(p, roots, cwds); ok {
			out[rel] = true
		}
	}
	for _, call := range calls {
		for _, m := range toolPathKey.FindAllStringSubmatch(call.Content, -1) {
			var p string
			if err := json.Unmarshal([]byte(`"`+m[1]+`"`), &p); err == nil {
				add(p)
			}
		}
		for _, m := range toolPatchFile.FindAllStringSubmatch(call.Content, -1) {
			add(m[1])
		}
	}
	return out
}

// relativeTo maps a tool path to a slash path relative to one of the roots.
func relativeTo(p string, roots, cwds []string) (string, bool) {
	candidates := []string{}
	if filepath.IsAbs(p) {
		candidates = append(candidates, filepath.Clean(p))
		// The agent may name the checkout through a symlinked path that git
		// resolved; rebase it onto the resolved working directory.
		for _, cwd := range cwds {
			for _, alt := range cwds {
				if rest, ok := strings.CutPrefix(p, cwd+string(filepath.Separator)); ok && alt != cwd {
					candidates = append(candidates, filepath.Join(alt, rest))
				}
			}
		}
	} else {
		for _, cwd := range cwds {
			candidates = append(candidates, filepath.Join(cwd, p))
		}
	}
	for _, c := range candidates {
		for _, r := range roots {
			rel, err := filepath.Rel(r, c)
			if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				continue
			}
			return filepath.ToSlash(rel), true
		}
	}
	return "", false
}

// uniqueDirs is dir and, when it differs, dir with symlinks resolved.
func uniqueDirs(dir string) []string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil
	}
	dir = filepath.Clean(dir)
	out := []string{dir}
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
		out = append(out, real)
	}
	return out
}
