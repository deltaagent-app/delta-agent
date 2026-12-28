package runner

import (
	"net/http"
	"strings"

	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/worktree"
)

// The start target operations: a task that continues one of this
// machine's branches or worktrees gets its checkout here. The server picks
// the checkout (the worktree that has the branch, or a new task worktree on
// it) and records it.

func (r *Runner) startTargetRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST "+runnerapi.PathWorktreeOnBranch, r.worktreeOnBranch)
	mux.HandleFunc("POST "+runnerapi.PathGitMergeBase, r.gitMergeBase)
}

// worktreeOnBranch checks an existing branch out into the task's new
// worktree under this runner's worktree folder.
func (r *Runner) worktreeOnBranch(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.WorktreeOnBranchRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	if strings.TrimSpace(in.TaskID) == "" || strings.TrimSpace(in.Branch) == "" {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "task_id and branch are required")
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	wt, err := r.wt.CreateOnBranch(ctx, in.Repo, in.TaskID, in.Branch, in.Base)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.WorktreePrepareResponse{
		Path: wt.Path, Branch: wt.Branch, BaseCommit: wt.BaseCommit, BaseBranch: wt.BaseBranch,
	})
}

func (r *Runner) gitMergeBase(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.MergeBaseRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	for _, rev := range []string{in.A, in.B} {
		// A revision git would read as an option is never one.
		if strings.TrimSpace(rev) == "" || strings.HasPrefix(rev, "-") {
			runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "a and b must name commits")
			return
		}
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	commit, err := worktree.MergeBase(ctx, in.Repo, in.A, in.B)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.MergeBaseResponse{Commit: commit})
}
