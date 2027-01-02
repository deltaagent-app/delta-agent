package runner

import (
	"net/http"
	"os"
	"path/filepath"

	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/runnerapi"
)

// openGuard reads the records of the repositories tasks here started with and
// adds the worktrees that have none yet. It runs before any git command.
func (r *Runner) openGuard() {
	store, err := gitguard.Open(filepath.Join(r.opts.DataDir, gitguard.Folder))
	if err != nil {
		r.log.Error("recorded repositories", "err", err)
	}
	r.guard, r.wt.Guard = store, store
	entries, err := os.ReadDir(r.wt.Root)
	if err != nil {
		return // no worktree was made yet
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if err := store.Adopt(filepath.Join(r.wt.Root, e.Name()), ""); err != nil {
			r.log.Warn("worktree not recorded", "err", err)
		}
	}
}

// gitGuard records the repository of a folder the server is about to grant a
// separate agent user, and refuses one that changed since.
func (r *Runner) gitGuard(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.GitGuardRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "dir", in.Dir) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	repo, err := r.guard.Isolate(ctx, in.Dir)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.GitGuardResponse{CommonDir: repo.CommonDir})
}

// gitTask works on the Git folder a task in the sandbox has of its own.
func (r *Runner) gitTask(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.GitTaskRequest
	if !runnerapi.Decode(w, req, &in) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	var out runnerapi.GitTaskResponse
	var err error
	switch in.Do {
	case runnerapi.GitTaskList:
		out.Tasks = r.guard.Tasks()
	case runnerapi.GitTaskTake:
		out.Taken, err = r.guard.Take(ctx, in.Task)
	case runnerapi.GitTaskOffer:
		err = r.guard.Offer(ctx, in.Task)
	case runnerapi.GitTaskSubtasks:
		out.Left, err = r.guard.OfferSubtasks(ctx, in.Task, in.Branches)
	case runnerapi.GitTaskRelease:
		out.Taken, err = r.guard.Release(ctx, in.Task, in.Force)
	default:
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "unknown operation on a task's Git folder")
		return
	}
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, out)
}

// gitLook looks at the repository of a run's folder for what a person's own
// Git would meet there (runnerapi.PathGitLook).
func (r *Runner) gitLook(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.GitLookRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "dir", in.Dir) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	if in.Start {
		if err := r.guard.Started(ctx, in.RunID, in.Dir); err != nil {
			writeGitError(w, err)
			return
		}
		runnerapi.WriteJSON(w, http.StatusOK, runnerapi.GitLookResponse{})
		return
	}
	look, err := r.guard.Look(ctx, in.RunID, in.Dir)
	if err != nil {
		writeGitError(w, err)
		return
	}
	if in.End {
		r.guard.Ended(in.RunID)
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.GitLookResponse{Replaced: look.Replaced, Programs: look.Programs, Moved: look.Moved})
}
