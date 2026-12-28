package worktree

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// maxHandoverBranches bounds the branches FindHandover asks the host about.
const maxHandoverBranches = 5

// Handover is a branch on the Git host, other than the task's own, that has
// every commit of the task's branch.
type Handover struct {
	Branch string
	// Request is the open request that takes Branch into the base. It is nil
	// when Branch is the base itself.
	Request *OpenRequest
}

// FindHandover reports where the commits of a branch wait or landed on the
// host when that is not under the branch's own name: on the base, which the
// local base may be behind, or on a branch that several tasks share and that
// has an open request into the base. It is nil when there is no such branch.
//
// Remote-tracking branches name the candidates, so a commit that was never
// pushed costs no network call. The host then has to confirm: a branch or a
// request that is gone since does not count, and neither does one whose tip is
// not here to compare with. An error means it could not be told.
//
// A request for the branch itself is not a handover (FindRequest), and neither
// is one on a host whose requests are read through its API.
func (m *Manager) FindHandover(ctx context.Context, repo, branch, base string) (*Handover, error) {
	root, err := m.repoRoot(ctx, repo)
	if err != nil {
		return nil, err
	}
	head, err := refHead(ctx, root, branch)
	if err != nil {
		return nil, err
	}
	d, err := requestDestination(ctx, root, branch, base)
	if err != nil {
		return nil, err
	}
	prefix := remoteBranchRef(d.Remote, "")
	out, err := git(ctx, root, "for-each-ref", "--sort=-committerdate", "--contains", head, "--format=%(refname)", prefix)
	if err != nil {
		return nil, fmt.Errorf("worktree: list the branches with a commit: %w", err)
	}
	var names []string
	onBase := false
	for _, ref := range strings.Fields(out) {
		switch name := strings.TrimPrefix(ref, prefix); name {
		case "HEAD", branch:
		case base:
			// The base of a fork is not the one a request goes into.
			onBase = d.TargetRemote == d.Remote
		default:
			if len(names) < maxHandoverBranches {
				names = append(names, name)
			}
		}
	}
	if onBase {
		names = slices.Insert(names, 0, base)
	}
	if len(names) == 0 {
		return nil, nil
	}

	remote, env, args, err := pinnedRemote(ctx, root, d, "url")
	if err != nil {
		return nil, err
	}
	ask := make([]string, len(names))
	for i, name := range names {
		ask[i] = "refs/heads/" + name
	}
	push, err := pushAddress(ctx, root, d.Remote)
	if err != nil {
		return nil, err
	}
	host, err := listRemote(ctx, root, env, args, remote, push, ask)
	if err != nil {
		return nil, err
	}
	var tool *requestTool
	for _, name := range names {
		tip := host.refs[name]
		if tip == "" || !hasCommit(ctx, root, tip) || !contains(ctx, root, head, tip) {
			continue
		}
		if name == base {
			return &Handover{Branch: name}, nil
		}
		if tool == nil {
			provider := DetectProvider(d.TargetURL)
			if provider == "" || provider.UsesAPI() {
				return nil, nil
			}
			if tool, err = readyRequestTool(ctx, root, provider, d); err != nil {
				return nil, err
			}
		}
		open, err := tool.open(ctx, name)
		if err != nil {
			return nil, tool.signInError(ctx, err, "")
		}
		if open != nil && open.Base == base {
			return &Handover{Branch: name, Request: open}, nil
		}
	}
	return nil, nil
}
