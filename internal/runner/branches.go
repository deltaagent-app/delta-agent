package runner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/worktree"
)

// The branch operations: the Branches page, the project
// checkout's switch, fetch and pull, and request status reads, for
// repositories on this machine. Each runs the worktree function the server
// runs for its own; the server decides what may be done (which rows, which
// tasks hold a checkout) and keeps the records.

func (r *Runner) branchRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST "+runnerapi.PathGitBranches, r.gitBranches)
	mux.HandleFunc("POST "+runnerapi.PathGitUnmerged, r.gitUnmerged)
	mux.HandleFunc("POST "+runnerapi.PathGitDeleteBranch, r.gitDeleteBranch)
	mux.HandleFunc("POST "+runnerapi.PathGitRemoveCheckout, r.gitRemoveCheckout)
	mux.HandleFunc("POST "+runnerapi.PathGitCheckoutState, r.gitCheckoutState)
	mux.HandleFunc("POST "+runnerapi.PathGitToplevel, r.gitToplevel)
	mux.HandleFunc("POST "+runnerapi.PathGitSwitch, r.gitSwitch)
	mux.HandleFunc("POST "+runnerapi.PathGitUpstream, r.gitUpstream)
	mux.HandleFunc("POST "+runnerapi.PathGitFetch, r.gitFetch)
	mux.HandleFunc("POST "+runnerapi.PathGitFastForward, r.gitFastForward)
	mux.HandleFunc("POST "+runnerapi.PathRequestStatus, r.requestStatus)
	mux.HandleFunc("POST "+runnerapi.PathRequestStatuses, r.requestStatuses)
	mux.HandleFunc("POST "+runnerapi.PathProjectRequests, r.projectRequests)
	mux.HandleFunc("POST "+runnerapi.PathGitUpstreamStatus, r.readUpstreamStatus)
	mux.HandleFunc("POST "+runnerapi.PathGitCheckoutPoint, r.gitCheckoutPoint)
	mux.HandleFunc("POST "+runnerapi.PathGitCheckoutMove, r.gitCheckoutMove)
}

func (r *Runner) gitBranches(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.BranchesRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	listing, err := worktree.ListBranches(ctx, in.Repo, in.Base, r.wt.Root)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, listing)
}

func (r *Runner) gitUnmerged(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.BranchRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	ahead, err := worktree.UnmergedCommits(ctx, in.Repo, in.Branch, in.Base)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.UnmergedResponse{Ahead: ahead})
}

// gitDeleteBranch deletes a branch; like a merge it runs to the end once
// begun.
func (r *Runner) gitDeleteBranch(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.BranchRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	head, err := worktree.DeleteBranch(ctx, in.Repo, in.Branch, in.Base, in.Force)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.DeletedBranchResponse{Head: head})
}

// gitRemoveCheckout removes one of a repository's worktrees for the
// Branches page's cleanup and for a task that continued a worktree outside
// this runner's worktree folder. Unlike worktree/remove, which only touches the
// worktrees this runner made for tasks, it takes any worktree the
// repository lists, as the cleanup does on the server, but never the main
// checkout and never a folder the repository does not list as its own.
func (r *Runner) gitRemoveCheckout(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.RemoveCheckoutRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) || !absolute(w, "path", in.Path) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	if err := ownCheckout(ctx, in.Repo, in.Path); err != nil {
		writeCheckoutRefusal(w, err)
		return
	}
	removed, err := r.wt.RemoveWithResult(ctx, in.Repo, in.Path, in.Force)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.RemovedResponse{Removed: removed})
}

// errMainCheckout and errNotListed refuse a removal of anything but one of
// the repository's worktrees.
var (
	errMainCheckout = errors.New("is the repository's main checkout, which cleanup never removes")
	errNotListed    = errors.New("is not one of the repository's worktrees")
)

// ownCheckout checks that path is one of repo's worktrees and not its main
// checkout.
func ownCheckout(ctx context.Context, repo, path string) error {
	checkouts, err := worktree.Checkouts(ctx, repo)
	if err != nil {
		return err
	}
	for _, c := range checkouts {
		if !worktree.Within(c.Path, path) || !worktree.Within(path, c.Path) {
			continue
		}
		if c.Main {
			return fmt.Errorf("%s %w", path, errMainCheckout)
		}
		return nil
	}
	return fmt.Errorf("%s %w", path, errNotListed)
}

func writeCheckoutRefusal(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errMainCheckout):
		runnerapi.WriteError(w, http.StatusConflict, runnerapi.CodeBusy, err.Error())
	case errors.Is(err, errNotListed):
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeOutsideWorkspace, err.Error())
	default:
		writeGitError(w, err)
	}
}

func (r *Runner) gitCheckoutState(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.RepoRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	state, err := worktree.CheckoutState(ctx, in.Repo)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, state)
}

func (r *Runner) gitToplevel(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.RepoRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	top, err := worktree.Toplevel(ctx, in.Repo)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.PathResponse{Path: top})
}

// gitSwitch checks out another branch. The server has found no live task
// in the work tree and holds its switch lock meanwhile; once begun the
// switch runs to the end.
func (r *Runner) gitSwitch(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.SwitchRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "dir", in.Dir) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	if err := worktree.SwitchBranch(ctx, in.Dir, in.Branch); err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, struct{}{})
}

func (r *Runner) gitUpstream(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.UpstreamRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "dir", in.Dir) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	read := worktree.BranchUpstream
	if in.Fetch {
		read = worktree.FetchTarget
	}
	up, err := read(ctx, in.Dir)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.UpstreamFrom(up))
}

// validUpstream refuses an upstream whose work tree is not an absolute
// path, or whose remote reads as a flag.
func validUpstream(w http.ResponseWriter, u runnerapi.Upstream) bool {
	if !absolute(w, "top", u.Top) {
		return false
	}
	if strings.HasPrefix(u.Remote, "-") || strings.HasPrefix(u.Branch, "-") {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "remote and branch must not start with -")
		return false
	}
	return true
}

// gitFetch fetches the upstream's remote: refs and objects only, never the
// work tree, so the server allows it while tasks work there.
func (r *Runner) gitFetch(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.Upstream
	if !runnerapi.Decode(w, req, &in) || !validUpstream(w, in) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	if err := worktree.FetchUpstream(ctx, in.Worktree()); err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, struct{}{})
}

// gitFastForward moves the checked-out branch to its upstream, never making
// a merge commit. The server has found no live task in the work tree and
// holds its switch lock meanwhile.
func (r *Runner) gitFastForward(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.Upstream
	if !runnerapi.Decode(w, req, &in) || !validUpstream(w, in) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	from, to, commits, err := worktree.FastForward(ctx, in.Worktree())
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.FastForwardResponse{From: from, To: to, Commits: commits})
}

// requestStatus reads a request's status with this machine's gh, glab or
// az, as signed in here. A Dir that is gone runs the CLI in the runner's
// own folder: every call names the host and repository itself.
func (r *Runner) requestStatus(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.RequestStatusRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	if strings.TrimSpace(in.URL) == "" {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "url is required")
		return
	}
	// A read changes nothing: it ends when the server stops waiting.
	ctx, cancel := context.WithTimeout(req.Context(), gitTimeout)
	defer cancel()
	if in.Holds != "" {
		holds, err := worktree.RequestHolds(ctx, in.URL, in.Holds, existingDir(in.Dir))
		if err != nil {
			writeGitError(w, err)
			return
		}
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.RequestHoldsResponse{Holds: &holds})
		return
	}
	st, err := worktree.RequestStatus(ctx, in.URL, existingDir(in.Dir))
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, st)
}

// requestStatuses is requestStatus for several requests, which share
// provider calls. One that could not be read fails alone.
func (r *Runner) requestStatuses(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.RequestStatusesRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), gitTimeout)
	defer cancel()
	out := runnerapi.RequestStatusesResponse{Results: make([]runnerapi.RequestStatusResult, len(in.URLs))}
	for i, res := range worktree.RequestStatuses(ctx, in.URLs, existingDir(in.Dir)) {
		if res.Err != nil {
			out.Results[i].Error = &runnerapi.Error{Code: runnerapi.CodeFor(res.Err), Message: res.Err.Error()}
			continue
		}
		out.Results[i].Status = res.Status
	}
	runnerapi.WriteJSON(w, http.StatusOK, out)
}

func (r *Runner) readUpstreamStatus(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.BranchRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), gitTimeout)
	defer cancel()
	state, err := worktree.ReadUpstreamStatus(ctx, in.Repo, in.Branch)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, state)
}

func (r *Runner) gitCheckoutPoint(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.CheckoutPointRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "dir", in.Dir) {
		return
	}
	point, err := worktree.ReadCheckoutPoint(req.Context(), in.Dir, in.Other)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, point)
}

// gitCheckoutMove moves a checkout; like a switch it runs to the end once begun.
func (r *Runner) gitCheckoutMove(w http.ResponseWriter, req *http.Request) {
	var in worktree.CheckoutMove
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "dir", in.Dir) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	if err := worktree.MoveCheckout(ctx, in); err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, struct{}{})
}

func (r *Runner) projectRequests(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.ProjectRequestsRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	ctx, cancel := context.WithTimeout(req.Context(), gitTimeout)
	defer cancel()
	urls, err := worktree.ProjectRequestURLs(ctx, in.Destination, in.Provider, existingDir(in.Dir))
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.ProjectRequestsResponse{URLs: urls})
}

// existingDir is dir, or "" (the runner's own folder) when it is gone.
func existingDir(dir string) string {
	if dir != "" {
		if exists, err := worktree.ExistsChecked(dir); err != nil || !exists {
			return ""
		}
	}
	return dir
}
