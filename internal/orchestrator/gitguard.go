package orchestrator

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/gitguard"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/store"
)

// The repositories tasks started with (package gitguard). Git on this machine
// runs commands a repository's configuration names, so it works on the
// recorded repository and never on one an agent put in its place.

// openGuard reads the records and adds what has none yet: worktrees from
// before there were records, and where agents are isolated, the folders they
// work in now. It runs before any git command.
func (o *Orchestrator) openGuard(ctx context.Context) {
	dir := strings.TrimSpace(o.conf().Storage.DataDir)
	if dir == "" && o.conf().Server.DB != "" {
		dir = filepath.Dir(o.conf().Server.DB)
	}
	if dir == "" {
		return // isolated agents need a data directory anyway
	}
	guard, err := gitguard.Open(filepath.Join(dir, gitguard.Folder))
	if err != nil {
		o.log.Error("recorded repositories", "err", err)
	}
	o.guard = guard
	if o.wt == nil {
		return
	}
	o.wt.Guard = guard
	isolated := o.containerEnabled() || o.conf().AgentUser.Enabled()
	opts := gitguard.Options{ConfigWritable: o.conf().AgentUser.Enabled()}
	isolate := func(path string) {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		if _, err := guard.Isolate(ctx, path, opts); err != nil {
			o.log.Warn("repository not recorded", "err", err)
		}
	}
	entries, _ := os.ReadDir(o.wt.Root)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		path, repo := filepath.Join(o.wt.Root, e.Name()), ""
		if task, err := o.st.GetTask(ctx, e.Name()); err == nil {
			repo = task.RepoPath
		}
		if err := guard.Adopt(path, repo); err != nil {
			o.log.Warn("worktree not recorded", "err", err)
			continue
		}
		if isolated {
			isolate(path)
		}
	}
	if !isolated {
		return
	}
	tasks, err := o.st.ListTasks(ctx, store.TaskFilter{Statuses: []model.TaskStatus{
		model.TaskStarting, model.TaskRunning, model.TaskNeedsInput, model.TaskWaiting, model.TaskReview,
	}})
	if err != nil {
		o.log.Warn("repositories of running tasks not recorded", "err", err)
		return
	}
	seen := map[string]bool{}
	for _, t := range tasks {
		if t.RunnerID != "" || seen[t.RepoPath] || !isDir(t.RepoPath) {
			continue
		}
		seen[t.RepoPath] = true
		if run, err := o.st.LatestRun(ctx, t.ID); err == nil && run.WorktreePath == "" {
			isolate(t.RepoPath)
		}
	}
}

// guardAgentRepository records the repository of cwd on the machine h before
// the agent user gets access to it, and refuses a folder whose repository
// changed since. It returns the git directory to grant, "" outside one.
func (o *Orchestrator) guardAgentRepository(ctx context.Context, h *host, cwd string) (string, error) {
	if !h.remote() {
		repo, err := o.guard.Isolate(ctx, cwd, gitguard.Options{ConfigWritable: true})
		if err != nil {
			return "", err
		}
		return repo.CommonDir, nil
	}
	if !h.rc.hello.Has(runnerapi.FeatureGitGuard) {
		// A runner of an older build keeps no records.
		return gitCommonDirOn(ctx, h, cwd), nil
	}
	var out runnerapi.GitGuardResponse
	if err := h.call(ctx, agentAccessTimeout, runnerapi.PathGitGuard, runnerapi.GitGuardRequest{Dir: cwd}, &out); err != nil {
		return "", err
	}
	return out.CommonDir, nil
}
