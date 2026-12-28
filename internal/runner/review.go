package runner

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/checkrun"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/projectfs"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/worktree"
)

// The review operations: what the server needs of this machine
// once a task's turn has settled. Each runs the same worktree, projectfs or
// checkrun code the server runs for a task on its own machine; the server
// keeps the decisions (which branch, which base, who may merge) and the
// records.

const (
	// maxCheckTimeout bounds one check the server asks for; the server's
	// own limit is 6 hours.
	maxCheckTimeout = 6 * time.Hour
	// maxCheckOutput bounds the output tail one check keeps.
	maxCheckOutput = 1 << 20
)

// checkEnvDrop are the variables a check never sees: Delta Agent credentials.
var checkEnvDrop = []string{"DELTA_AGENT_TOKEN", TokenEnv}

// busyError refuses a merge into a checkout a live task works in.
type busyError struct{ msg string }

func (e *busyError) Error() string { return e.msg }

// busyGuard refuses a merge into a checkout that holds a directory a live
// task works in, as the server's mergeGuard does for its own machine.
func busyGuard(busy []runnerapi.LiveDir) func(worktree.Checkout) error {
	return func(c worktree.Checkout) error {
		tasks := map[string]bool{}
		for _, d := range busy {
			if d.Dir != "" && worktree.Within(c.Path, d.Dir) {
				tasks[d.Task] = true
			}
		}
		if len(tasks) == 0 {
			return nil
		}
		where := "repository"
		if !c.Main {
			where = "worktree " + c.Path
		}
		return &busyError{msg: fmt.Sprintf("%s has %d live task(s); stop them before merging into %s",
			where, len(tasks), c.Branch)}
	}
}

func (r *Runner) gitMainCheckout(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.RepoRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	main, err := worktree.MainCheckout(ctx, in.Repo)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.PathResponse{Path: main})
}

func (r *Runner) gitDefaultBranch(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.RepoRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	branch, err := worktree.DefaultBranch(ctx, in.Repo)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.BranchResponse{Branch: branch})
}

func (r *Runner) gitCheckouts(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.RepoRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	checkouts, err := worktree.Checkouts(ctx, in.Repo)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.CheckoutsResponse{Checkouts: runnerapi.CheckoutsFrom(checkouts)})
}

func (r *Runner) gitBranchStatus(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.BranchStatusRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	listing, branch, err := worktree.BranchStatus(ctx, in.Repo, in.Branch, in.Base, r.wt.Root)
	if err != nil {
		if errors.Is(err, worktree.ErrBranchMissing) && listing != nil {
			// The repository was read and the branch is not in it.
			runnerapi.WriteError(w, http.StatusConflict, runnerapi.CodeBranchGone, err.Error())
			return
		}
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.BranchStatusResponse{Repo: *listing, Branch: *branch})
}

// gitMerge merges with the server's live tasks on this machine as the
// guard. It runs to the end even when the server stops waiting, so git is
// never cut off mid-merge.
func (r *Runner) gitMerge(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.MergeRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	out, err := worktree.MergeInto(ctx, in.Repo, in.Branch, in.Base, busyGuard(in.Busy))
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.MergeResponse{
		Commit: out.Commit, Method: out.Method, Checkout: out.Checkout, AlreadyMerged: out.AlreadyMerged,
	})
}

func (r *Runner) gitStatus(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.RepoRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	status, err := worktree.Status(ctx, in.Repo)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, status)
}

func (r *Runner) requestTarget(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.RequestTargetRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	target, err := r.wt.PullRequestTarget(ctx, in.Repo, in.Branch, in.Base)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, target)
}

// requestOpen pushes the branch and opens its request with this machine's
// git and gh, glab or az, as signed in here. Like a merge it runs to the end
// once begun.
func (r *Runner) requestOpen(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.RequestOpenRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	if in.Worktree != "" && !absolute(w, "worktree", in.Worktree) {
		return
	}
	provider, ok := worktree.ParseProvider(in.Provider)
	if !ok {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid,
			fmt.Sprintf("unknown request provider %q", in.Provider))
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	pr, err := r.wt.OpenPullRequest(ctx, worktree.PullRequestInput{
		Repo: in.Repo, Worktree: in.Worktree, Branch: in.Branch, BaseBranch: in.Base,
		Title: in.Title, Body: in.Body, Provider: provider, Expected: in.Expected,
		Draft: in.Draft, Commit: in.Commit, Single: in.Single,
	})
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, pr)
}

func (r *Runner) requestFind(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.RequestFindRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "repo", in.Repo) {
		return
	}
	ctx, cancel := gitContext(req)
	defer cancel()
	found, err := worktree.FindRequest(ctx, in.Repo, in.Branch, in.Since)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.RequestFindResponse{Found: found})
}

// fsList and fsRead serve the files pane of a project whose checkout is on
// this machine, read-only and confined to the checkout by projectfs.
func (r *Runner) fsList(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.FSRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "root", in.Root) {
		return
	}
	listing, err := projectfs.List(in.Root, in.Path)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, listing)
}

func (r *Runner) fsRead(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.FSRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "root", in.Root) {
		return
	}
	file, err := projectfs.Read(in.Root, in.Path)
	if err != nil {
		writeGitError(w, err)
		return
	}
	runnerapi.WriteJSON(w, http.StatusOK, file)
}

// checkCgroupRoot is the cgroup v2 mount a check's scope is stopped
// through; a test points it at a fake tree.
var checkCgroupRoot = checkrun.DefaultCgroupRoot

// checkRun runs one project check in a task's checkout here and answers
// when it ends: sh -c as the runner's user, or where the server's isolation
// puts it: the process the server prepared (the agent user's sudo
// line, a systemd scope around either form), stopped as it says, or a
// one-shot container like the task's, removed once it ends. The server
// ending the call (a cancel, a new turn, its shutdown) or the tunnel
// dropping ends the request's context, which stops the check the same way
// a timeout does, so nothing it started is left running here.
func (r *Runner) checkRun(w http.ResponseWriter, req *http.Request) {
	var in runnerapi.CheckRunRequest
	if !runnerapi.Decode(w, req, &in) || !absolute(w, "dir", in.Dir) {
		return
	}
	if strings.TrimSpace(in.Command) == "" {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, "command is required")
		return
	}
	timeout := time.Duration(in.TimeoutMS) * time.Millisecond
	if timeout <= 0 || timeout > maxCheckTimeout {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid,
			fmt.Sprintf("timeout_ms must be between 1 and %d", maxCheckTimeout.Milliseconds()))
		return
	}
	maxOutput := in.MaxOutput
	if maxOutput <= 0 || maxOutput > maxCheckOutput {
		maxOutput = maxCheckOutput
	}
	if msg := checkRunInvalid(in); msg != "" {
		runnerapi.WriteError(w, http.StatusBadRequest, runnerapi.CodeInvalid, msg)
		return
	}
	if res, bad := checkrun.DirResult(in.Dir); bad {
		writeCheckResult(w, res, "", "")
		return
	}
	ctx := req.Context()
	ranOn := worktree.WatchTree(ctx, in.Dir)
	var p checkrun.Process
	switch {
	case in.Container != nil:
		var err error
		if p, err = r.checkContainer(ctx, in.Container, in.Dir, in.Command); err != nil {
			if ctx.Err() != nil {
				writeCheckResult(w, checkrun.Result{Status: model.CheckCancelled}, "", "")
				return
			}
			runnerapi.WriteError(w, http.StatusConflict, runnerapi.CodeCheckStart, err.Error())
			return
		}
	case len(in.Argv) > 0:
		p = checkrun.Process{
			Argv: in.Argv, Cwd: in.Cwd, Env: checkEnv(in.EnvKeep),
			Session: in.Session, ScopeUnit: in.ScopeUnit, ScopeRemove: in.ScopeRemove, CgroupRoot: checkCgroupRoot,
		}
		if p.Cwd == "" {
			p.Cwd = in.Dir
		}
		if a := in.AgentUser; a != nil {
			stop := &checkrun.AgentStop{Sudo: a.Sudo, User: a.User, Env: checkEnv(a.EnvKeep), Log: r.log}
			p.Signal = stop.Signal
		}
	default:
		p = checkrun.Process{Argv: []string{"sh", "-c", in.Command}, Cwd: in.Dir, Env: checkEnv(nil)}
	}
	res := checkrun.RunProcess(ctx, p, timeout, maxOutput)
	r.log.Debug("check ran", "dir", in.Dir, "status", res.Status, "duration", res.Duration.String(),
		"container", in.Container != nil, "scope", in.ScopeUnit, "agent_user", in.AgentUser != nil)
	commit, tree := ranOn(ctx)
	writeCheckResult(w, res, commit, tree)
}

// checkRunInvalid says what is wrong with an isolated check's request, ""
// when nothing is.
func checkRunInvalid(in runnerapi.CheckRunRequest) string {
	plain := len(in.Argv) == 0
	switch {
	case !plain && in.Container != nil:
		return "argv and container are exclusive"
	case plain && (in.Cwd != "" || len(in.EnvKeep) > 0 || in.Session || in.ScopeUnit != "" || in.ScopeRemove || in.AgentUser != nil):
		return "cwd, env_keep, session, scope_unit, scope_remove and agent_user go with argv"
	case in.ScopeRemove && in.ScopeUnit == "":
		return "scope_remove goes with scope_unit"
	case !plain && in.Argv[0] == "":
		return "argv names no program"
	case in.Cwd != "" && !filepath.IsAbs(in.Cwd):
		return "cwd must be an absolute path"
	case in.ScopeUnit != "" && (strings.ContainsRune(in.ScopeUnit, '/') || !strings.HasSuffix(in.ScopeUnit, ".scope")):
		return "scope_unit must name a scope"
	case in.AgentUser != nil && (strings.TrimSpace(in.AgentUser.User) == "" || !filepath.IsAbs(in.AgentUser.Sudo)):
		return "agent_user needs a user and the absolute path of sudo"
	}
	return ""
}

// checkEnv is a check's environment: the runner's own without Delta Agent
// credentials, or, when keep names variables, only those of them.
func checkEnv(keep []string) []string {
	if len(keep) == 0 {
		return checkrun.Environ(checkEnvDrop...)
	}
	keep = slices.DeleteFunc(slices.Clone(keep), func(name string) bool { return slices.Contains(checkEnvDrop, name) })
	return checkrun.EnvironOnly(keep...)
}

// writeCheckResult answers with how a check ended and what it ran on.
func writeCheckResult(w http.ResponseWriter, res checkrun.Result, commit, tree string) {
	runnerapi.WriteJSON(w, http.StatusOK, runnerapi.CheckRunResponse{
		Status: string(res.Status), ExitCode: res.ExitCode, Output: res.Output, Truncated: res.Truncated,
		Reason: res.Reason, DurationMS: res.Duration.Milliseconds(), Commit: commit, Tree: tree,
	})
}
