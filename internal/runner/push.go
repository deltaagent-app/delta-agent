package runner

import (
	"net/http"

	"deltaagent.app/delta-agent/internal/runnerapi"
)

// gitPushState asks the Git host, with this machine's sign-in, where a branch
// stands (runnerapi's push.go). It changes nothing.
func (r *Runner) gitPushState(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.PushStateRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	state, err := r.wt.ReadPush(ctx, in.PushQuery)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, state)
}
