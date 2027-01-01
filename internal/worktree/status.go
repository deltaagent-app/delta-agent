package worktree

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// MaxStatusEntries caps one status report. A checkout with more changed or
// ignored paths comes back cut, with Truncated set.
const MaxStatusEntries = 5000

// statusTimeout bounds one status run so a huge checkout cannot hold the
// request open.
const statusTimeout = 15 * time.Second

// Status reports the git state of the files under dir for the file pane, with
// paths relative to dir. A folder outside any git work tree, or a machine
// without git, is not an error: it returns Git false.
//
// The run passes --no-optional-locks, so it never takes index.lock and cannot
// make an agent's own git command in the same checkout fail. Untracked and
// ignored folders are reported once, as the folder (git's "normal" and
// "matching" modes), rather than file by file.
func Status(ctx context.Context, dir string) (*model.GitStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, statusTimeout)
	defer cancel()

	none := &model.GitStatus{Entries: []model.GitPathStatus{}}
	out, err := git(ctx, dir, "rev-parse", "--is-inside-work-tree", "--show-prefix")
	if err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("worktree: status: %w", ctx.Err())
		}
		if errors.Is(err, ErrRepositoryChanged) {
			return nil, err
		}
		return none, nil
	}
	lines := strings.SplitN(out, "\n", 3)
	if strings.TrimSpace(lines[0]) != "true" {
		return none, nil
	}
	prefix := ""
	if len(lines) > 1 {
		prefix = strings.TrimSpace(lines[1])
	}

	out, err = git(ctx, dir, "--no-optional-locks", "status",
		"--porcelain=v2", "-z", "--branch",
		"--untracked-files=normal", "--ignored=matching",
		"--", ".")
	if err != nil {
		return nil, fmt.Errorf("worktree: status: %w", err)
	}
	entries, truncated := parseStatus(out, prefix)
	status := &model.GitStatus{Git: true, Entries: entries, Truncated: truncated}
	status.Branch, status.Head, status.Detached = parseStatusBranch(out)
	status.Upstream, status.Ahead, status.Behind, status.UpstreamKnown = parseStatusUpstream(out)
	if status.Branch != "" {
		statusRemote(ctx, dir, status)
	}
	if status.Upstream != "" || status.Remote != "" {
		status.FetchedAt = lastFetch(ctx, dir)
	}
	return status, nil
}

// statusRemote fills in the remote a fetch for the checked-out branch
// updates and, for a branch without tracking configuration, the upstream
// BranchUpstream infers (its remote's branch of the same name) with the
// commits ahead and behind it. It reads configuration and refs only.
func statusRemote(ctx context.Context, dir string, status *model.GitStatus) {
	configured, _ := git(ctx, dir, "config", "--get", "branch."+status.Branch+".remote")
	configured = strings.TrimSpace(configured)
	if status.Upstream != "" {
		// git status names an upstream whenever one is configured, even one
		// whose remote-tracking branch is gone.
		if configured != "." {
			status.Remote = configured
		}
		return
	}
	remote, _, ok, err := sameNameUpstream(ctx, dir, status.Branch, configured)
	if err != nil {
		return
	}
	status.Remote = remote
	if !ok {
		return
	}
	status.Upstream, status.UpstreamInferred = remote+"/"+status.Branch, true
	if status.Head == "" {
		return
	}
	out, err := git(ctx, dir, "rev-list", "--left-right", "--count",
		"HEAD..."+remoteBranchRef(remote, status.Branch))
	if err != nil {
		return
	}
	status.Ahead, status.Behind, status.UpstreamKnown = parseUpstreamCounts(out)
}

func parseUpstreamCounts(out string) (ahead, behind int, ok bool) {
	counts := strings.Fields(out)
	if len(counts) != 2 {
		return 0, 0, false
	}
	ahead, aheadErr := strconv.Atoi(counts[0])
	behind, behindErr := strconv.Atoi(counts[1])
	return ahead, behind, aheadErr == nil && behindErr == nil
}

// lastFetch reports when the repository holding dir last fetched, from the
// time git wrote FETCH_HEAD; nil when it never has or the time is unreadable.
func lastFetch(ctx context.Context, dir string) *time.Time {
	out, err := git(ctx, dir, "rev-parse", "--path-format=absolute", "--git-path", "FETCH_HEAD")
	if err != nil {
		return nil
	}
	path := strings.TrimSpace(out)
	if path == "" {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil
	}
	at := info.ModTime().UTC()
	return &at
}

// parseStatusBranch reads the "# branch.oid" and "# branch.head" headers that
// --branch puts before the entries: the checked-out branch (empty when
// detached) and the commit HEAD points at (empty before the first commit).
func parseStatusBranch(out string) (branch, head string, detached bool) {
	for _, record := range strings.Split(out, "\x00") {
		rest, ok := strings.CutPrefix(record, "# ")
		if !ok {
			break // the headers come first
		}
		key, value, _ := strings.Cut(rest, " ")
		switch key {
		case "branch.oid":
			if value != "(initial)" {
				head = value
			}
		case "branch.head":
			if value == "(detached)" {
				detached = true
			} else {
				branch = value
			}
		}
	}
	return branch, head, detached
}

// parseStatusUpstream reads the "# branch.upstream" and "# branch.ab" headers:
// the upstream the branch tracks and how many commits it is ahead of and
// behind it, as of the last fetch. A branch without an upstream has neither.
func parseStatusUpstream(out string) (upstream string, ahead, behind int, known bool) {
	for _, record := range strings.Split(out, "\x00") {
		rest, ok := strings.CutPrefix(record, "# ")
		if !ok {
			break
		}
		key, value, _ := strings.Cut(rest, " ")
		switch key {
		case "branch.upstream":
			upstream = value
		case "branch.ab":
			a, b, _ := strings.Cut(value, " ")
			ahead, behind, known = parseUpstreamCounts(strings.TrimPrefix(a, "+") + " " + strings.TrimPrefix(b, "-"))
		}
	}
	return upstream, ahead, behind, known
}

// parseStatus reads `git status --porcelain=v2 -z` output. Porcelain paths are
// relative to the repository root; prefix (from rev-parse --show-prefix, with
// its trailing slash) is cut so the result is relative to the listed folder.
func parseStatus(out, prefix string) ([]model.GitPathStatus, bool) {
	entries := []model.GitPathStatus{}
	records := strings.Split(out, "\x00")
	for i := 0; i < len(records); i++ {
		record := records[i]
		if len(record) < 3 {
			continue
		}
		var (
			path   string
			status model.GitFileStatus
		)
		switch record[0] {
		case '1': // 1 XY sub mH mI mW hH hI path
			fields := strings.SplitN(record, " ", 9)
			if len(fields) < 9 {
				continue
			}
			path, status = fields[8], changeStatus(fields[1])
		case '2': // 2 XY sub mH mI mW hH hI Xscore path, then origPath
			fields := strings.SplitN(record, " ", 10)
			i++ // the original path is the next record
			if len(fields) < 10 {
				continue
			}
			path, status = fields[9], changeStatus(fields[1])
		case 'u': // u XY sub m1 m2 m3 mW h1 h2 h3 path
			fields := strings.SplitN(record, " ", 11)
			if len(fields) < 11 {
				continue
			}
			path, status = fields[10], model.GitConflicted
		case '?':
			path, status = record[2:], model.GitUntracked
		case '!':
			path, status = record[2:], model.GitIgnored
		default:
			continue // "#" headers
		}
		rel, ok := strings.CutPrefix(strings.TrimSuffix(path, "/"), prefix)
		if !ok || rel == "" {
			continue
		}
		if len(entries) == MaxStatusEntries {
			return entries, true
		}
		entries = append(entries, model.GitPathStatus{Path: rel, Status: status})
	}
	return entries, false
}

// changeStatus maps a porcelain XY pair (index, work tree) to what the file
// pane shows. A deletion on either side wins, since the file is gone or going;
// a path new to the index is added even if it was edited since.
func changeStatus(xy string) model.GitFileStatus {
	if len(xy) != 2 {
		return model.GitModified
	}
	x, y := xy[0], xy[1]
	switch {
	case x == 'D' || y == 'D':
		return model.GitDeleted
	case x == 'A' || x == 'C':
		return model.GitAdded
	case x == 'R':
		return model.GitRenamed
	default:
		return model.GitModified
	}
}
