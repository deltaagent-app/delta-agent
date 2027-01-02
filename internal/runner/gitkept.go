package runner

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/worktree"
)

// gitKept is about the commits of a task that were kept apart from its branch.
func (r *Runner) gitKept(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.GitKeptRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	var out runnerapi.GitKeptResponse
	var err error
	switch in.Do {
	case runnerapi.GitKeptList:
		out.Kept, err = r.guard.KeptCommits(ctx, in.KeptQuery)
	case runnerapi.GitKeptDiff:
		out.Diff, err = worktree.KeptDiff(ctx, r.guard, in.KeptChoice)
	case runnerapi.GitKeptSettle:
		err = r.guard.SettleKept(ctx, in.KeptChoice)
	default:
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "unknown operation on a task's kept commits")
		return
	}
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, out)
}
