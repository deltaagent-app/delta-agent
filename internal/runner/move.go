package runner

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/worktree"
)

// Moving a task to or from this runner: the server asks the
// machine a task leaves for a bundle of its branch and checkout, and hands
// it to the machine the task moves to. Both ends run internal/worktree.

const (
	// moveTimeout bounds writing or applying one bundle: a repository the
	// receiver shares no history with travels whole.
	moveTimeout = 30 * time.Minute
	// maxMoveBytes bounds one bundle this runner receives.
	maxMoveBytes = 4 << 30
)

// moveDir is a private folder for the bundles this runner writes or
// receives.
func (r *Runner) moveDir() (string, error) {
	dir := filepath.Join(r.opts.DataDir, "move")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	return dir, nil
}

func (r *Runner) moveCheck(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.MoveCheckRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	have, err := worktree.HaveCommits(ctx, in.Repo, in.Commits)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.MoveCheckResponse{Have: have})
}

// moveBundle answers with a bundle of a task's branch and checkout. Only a
// worktree this runner made is read; when it is gone the branch comes from
// the repository named.
func (r *Runner) moveBundle(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.MoveBundleRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "path", in.Path) {
		return
	}
	if !below(r.wt.Root, in.Path) {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeOutsideWorkspace, in.Path+" is not one of this runner's worktrees")
		return
	}
	if in.Repo != "" && !absolute(w, "repo", in.Repo) {
		return
	}
	dir, err := r.moveDir()
	if err != nil {
		runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	tmp, err := os.MkdirTemp(dir, "out-")
	if err != nil {
		runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	defer os.RemoveAll(tmp)
	file := filepath.Join(tmp, "task.bundle")
	// The server waits for the bundle: when it gives up there is no one to
	// send it to.
	ctx, cancel := context.WithTimeout(req.Context(), moveTimeout)
	defer cancel()
	out, err := worktree.BundleTask(ctx, worktree.BundleRequest{
		Path: in.Path, Repo: in.Repo, Branch: in.Branch, Exclude: in.Exclude, Label: in.Label,
	}, file)
	if err != nil {
		writeGitError(w, err)
		return
	}
	meta := runnerapi.MoveBundled{
		Repo: out.Repo, Head: out.Head, Commits: out.Commits, Changes: out.Changes,
		ChangesRef: out.ChangesRef, Checkout: out.Checkout, Empty: out.Empty,
	}
	if err := runnerapi.WriteMoveHeader(w, meta); err != nil {
		runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	if out.Empty {
		w.Header().Set("Content-Length", "0")
		w.WriteHeader(http.StatusOK)
		return
	}
	f, err := os.Open(file)
	if err != nil {
		w.Header().Del(runnerapi.MoveHeader)
		runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
		return
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil {
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	}
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, f); err != nil {
		r.log.Warn("move: send the bundle", "path", in.Path, "err", err)
	}
}

// moveImport receives a moved task's bundle and checks its branch out in
// the task's worktree here.
func (r *Runner) moveImport(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.MoveImportRequest
	if !runnerapi.DecodeMoveHeader(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	if strings.TrimSpace(in.TaskID) == "" {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "task_id is required")
		return
	}
	file := ""
	if req.ContentLength != 0 {
		dir, err := r.moveDir()
		if err != nil {
			runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
			return
		}
		tmp, err := os.MkdirTemp(dir, "in-")
		if err != nil {
			runnerapi.WriteError(w, http.StatusInternalServerError, "", err.Error())
			return
		}
		defer os.RemoveAll(tmp)
		file = filepath.Join(tmp, "task.bundle")
		n, err := receive(file, http.MaxBytesReader(w, req.Body, maxMoveBytes))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				runnerapi.WriteError(w, http.StatusRequestEntityTooLarge, runnerapi.CodeTooLarge, "the bundle is larger than this runner accepts")
				return
			}
			runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "receive the bundle: "+err.Error())
			return
		}
		if n == 0 {
			file = ""
		}
	}
	// Once git starts it finishes: the server removes a checkout it could
	// not record.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), moveTimeout)
	defer cancel()
	wt, err := r.wt.ImportTask(ctx, in.Repo, in.TaskID, worktree.Incoming{
		Branch: in.Branch, Head: in.Head, BranchRef: in.BranchRef, Base: in.Base,
		Changes: in.Changes, ChangesRef: in.ChangesRef,
	}, file)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.WorktreePrepareResponse{
		Path: wt.Path, Branch: wt.Branch, BaseCommit: wt.BaseCommit, BaseBranch: wt.BaseBranch,
	})
}

// moveRemove removes the checkout a moved task left here, if nothing
// changed in it since it was bundled.
func (r *Runner) moveRemove(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.MoveRemoveRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) || !absolute(w, "path", in.Path) {
		return
	}
	if !below(r.wt.Root, in.Path) {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeOutsideWorkspace, in.Path+" is not one of this runner's worktrees")
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	removed, err := r.wt.RemoveMoved(ctx, in.Repo, in.Path, in.Head, in.Changes)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.RemovedResponse{Removed: removed})
}

// receive writes body to file and reports how many bytes it held.
func receive(file string, body io.Reader) (int64, error) {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	n, err := io.Copy(f, body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return n, err
}
