package worktree

import (
	"context"
	"errors"
	"strings"
)

// UpstreamStatus compares a checked-out branch with the live upstream ref.
// Different means the remote tip is not present locally, so its relationship
// to the local tip cannot be calculated from local objects.
type UpstreamStatus struct {
	State  string `json:"state"`
	Ref    string `json:"ref,omitempty"`
	Ahead  *int   `json:"ahead,omitempty"`
	Behind *int   `json:"behind,omitempty"`
}

// ReadUpstreamStatus checks the upstream without downloading objects or
// updating refs. Local history can give exact counts only when both tips are
// present.
func ReadUpstreamStatus(ctx context.Context, dir, branch string) (*UpstreamStatus, error) {
	top, err := Toplevel(ctx, dir)
	if err != nil {
		return nil, err
	}
	if branch == "" {
		branch = CheckedOutBranch(ctx, top)
	}
	up, _, err := trackingBranch(ctx, top, branch)
	if errors.Is(err, ErrNoUpstream) {
		return &UpstreamStatus{State: "no_upstream"}, nil
	}
	if err != nil {
		return nil, err
	}
	if up.Remote == "" {
		return &UpstreamStatus{State: "no_upstream"}, nil
	}
	if up.Remote == "." {
		return &UpstreamStatus{State: "local_upstream", Ref: up.Name}, nil
	}
	if merge, err := git(ctx, up.Top, "config", "--get", "branch."+up.Branch+".merge"); err == nil {
		var ok bool
		branch, ok = strings.CutPrefix(strings.TrimSpace(merge), "refs/heads/")
		if !ok || !validBranchName(branch) {
			return &UpstreamStatus{State: "no_upstream"}, nil
		}
	}
	out := &UpstreamStatus{State: "missing", Ref: up.Remote + "/" + branch}
	address, _ := git(ctx, up.Top, "remote", "get-url", "--", up.Remote)
	refs, err := listRemote(ctx, up.Top, pullEnv, nil, up.Remote, trimNL(address), []string{"refs/heads/" + branch})
	if err != nil {
		return nil, err
	}
	remote := refs.refs[branch]
	if remote == "" {
		return out, nil
	}
	head, err := refHead(ctx, up.Top, up.Branch)
	if err != nil {
		return out, err
	}
	counts, err := gitEnv(ctx, up.Top, []string{"GIT_NO_LAZY_FETCH=1"}, "rev-list", "--left-right", "--count", head+"..."+remote)
	if err != nil {
		out.State = "different"
		return out, nil
	}
	ahead, behind, ok := parseUpstreamCounts(counts)
	if !ok {
		out.State = "different"
		return out, nil
	}
	out.Ahead, out.Behind = &ahead, &behind
	switch {
	case ahead > 0 && behind > 0:
		out.State = "diverged"
	case ahead > 0:
		out.State = "ahead"
	case behind > 0:
		out.State = "behind"
	default:
		out.State = "up_to_date"
	}
	return out, nil
}
