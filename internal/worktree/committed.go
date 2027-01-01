package worktree

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"deltaagent.app/delta-agent/internal/childproc"
	"deltaagent.app/delta-agent/internal/gitguard"
)

// Reading committed files without a checkout: the names and the contents
// come out of the last commit's objects, never out of the folder. A symbolic
// link is an object of its own there, so nothing is followed anywhere.

// CommittedEntry is a file or a folder at the top of a commit's tree.
type CommittedEntry struct {
	Name string
	// Dir is a folder. Regular is a file with contents of its own: not a
	// symbolic link and not another repository (a submodule).
	Dir, Regular bool
	// Size is a regular file's.
	Size int64

	object string
}

// maxCommittedList bounds what CommittedEntries reads of the tree.
const maxCommittedList = 1 << 20

// CommittedEntries lists dir as the last commit has it, one level deep. dir
// is a folder in a checkout, not necessarily its root. ErrNotRepository when
// there is no commit to read.
func CommittedEntries(ctx context.Context, dir string) ([]CommittedEntry, error) {
	out, more, err := gitRead(ctx, dir, maxCommittedList, "ls-tree", "-z", "--long", "--full-tree", "HEAD:./")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNotRepository, err)
	}
	if more {
		out = out[:bytes.LastIndexByte(out, 0)+1] // the last name is cut
	}
	var entries []CommittedEntry
	for line := range strings.SplitSeq(string(out), "\x00") {
		// <mode> <type> <object> <size, padded>\t<name>
		meta, name, ok := strings.Cut(line, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 4 {
			continue
		}
		e := CommittedEntry{Name: name, Dir: fields[1] == "tree", object: fields[2],
			Regular: fields[1] == "blob" && strings.HasPrefix(fields[0], "100")}
		if e.Regular {
			if e.Size, err = strconv.ParseInt(fields[3], 10, 64); err != nil {
				continue
			}
		}
		entries = append(entries, e)
	}
	return entries, nil
}

// CommittedFile reads at most limit bytes of a regular file CommittedEntries
// listed. more is true when it holds more than that.
func CommittedFile(ctx context.Context, dir string, e CommittedEntry, limit int64) (data []byte, more bool, err error) {
	if !e.Regular {
		return nil, false, errors.New("worktree: not a regular file: " + e.Name)
	}
	return gitRead(ctx, dir, limit, "cat-file", "blob", e.object)
}

// gitRead runs git and returns at most limit bytes of what it prints. It
// fetches nothing a partial clone left out and takes no lock.
func gitRead(ctx context.Context, dir string, limit int64, args ...string) (data []byte, more bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	full := append([]string{"-C", dir}, args...)
	cmd, err := gitguard.Command(ctx, dir, args...)
	if err != nil {
		return nil, false, err
	}
	cmd.Env = append(cmd.Environ(), "GIT_NO_LAZY_FETCH=1", "GIT_OPTIONAL_LOCKS=0", "GIT_TERMINAL_PROMPT=0")
	childproc.Bound(cmd)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, false, err
	}
	if err := cmd.Start(); err != nil {
		return nil, false, err
	}
	data, err = io.ReadAll(io.LimitReader(stdout, limit+1))
	if int64(len(data)) > limit {
		// The rest is not wanted: git ends on the closed pipe or here.
		cancel()
		_ = cmd.Wait()
		return data[:limit], true, nil
	}
	if werr := childproc.Settle(cmd.Wait()); err == nil && werr != nil {
		err = &CommandError{Args: full, Err: werr, Stderr: stderr.String()}
	}
	if err != nil {
		return nil, false, err
	}
	return data, false, nil
}
