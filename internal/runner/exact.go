package runner

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/worktree"
)

// The merge of exactly what was checked, for a task an agent finishes by
// itself (runnerapi's exact.go).

func (r *Runner) exactRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST "+runnerapi.PathGitExactState, r.gitExactState)
	mux.HandleFunc("POST "+runnerapi.PathGitExactMerge, r.gitExactMerge)
	mux.HandleFunc("POST "+runnerapi.PathGitPushState, r.gitPushState)
	mux.HandleFunc("POST "+runnerapi.PathGitPushExact, r.gitPushExact)
}

func (r *Runner) gitExactState(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.ExactStateRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "dir", in.Dir) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	state, err := worktree.ReadExact(ctx, in.Dir, in.Branch, in.Base)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, state)
}

// gitExactMerge runs to the end even when the server stops waiting, as
// gitMerge does.
func (r *Runner) gitExactMerge(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.ExactMergeRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	out, err := worktree.MergeExact(ctx, in.Repo, in.ExactMerge, busyGuard(in.Busy))
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.MergeResponse{
		Commit: out.Commit, Method: out.Method, Checkout: out.Checkout, AlreadyMerged: out.AlreadyMerged,
	})
}
