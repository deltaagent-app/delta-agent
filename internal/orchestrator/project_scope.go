package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

// Project scoping inside request bodies. A body may name rows and
// folders of a project, and the guard only sees project_id and the path's row.
// Every row a body names must belong to the request's project, for every
// caller: a project is the tenant, as resolveArtifactRefs and
// resolveImageRefs already enforce. An unfiled row (project_id null/empty) is
// legacy data of no project, never shared: only an unfiled request may name
// it. A limited caller (a person an admin limited to some projects, or an
// agent's run token) may in addition only name a repo_path inside the
// project's folder or one of its worktrees, or, for a follow-up or subtask,
// the folder its parent task has.

// sameProject reports whether a row's project is projectID. The empty id is
// unfiled and matches only another unfiled request.
func sameProject(rowProject, projectID string) bool {
	return strings.TrimSpace(rowProject) == strings.TrimSpace(projectID)
}

// callerReachesProject reports whether c reaches projectID. Unrestricted
// callers reach every project (the operator token, admins, accounts with every
// project). The agent of a task reaches that task's project only; a limited
// person, or an agent of Agent mode that acts for them, reaches the projects
// granted to them.
func (o *Orchestrator) callerReachesProject(ctx context.Context, c Caller, projectID string) (bool, error) {
	projectID = strings.TrimSpace(projectID)
	switch {
	case c.Agent && !c.thread:
		if projectID == "" || strings.TrimSpace(c.TaskID) == "" {
			return false, nil
		}
		task, err := o.st.GetTask(ctx, strings.TrimSpace(c.TaskID))
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return false, nil
			}
			return false, err
		}
		return task != nil && task.ProjectID == projectID, nil
	case c.projects != nil:
		return projectID != "" && c.projects[projectID], nil
	default:
		return true, nil
	}
}

// projectWorktreePaths returns the folders a project's own worktrees occupy:
// recorded run and start-target paths, and the manager's deterministic folder
// for each of the project's worktree tasks.
func (o *Orchestrator) projectWorktreePaths(ctx context.Context, projectID string) ([]string, error) {
	paths, err := o.st.ListProjectWorktreePaths(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if root := o.wtRoot(); root != "" {
		tasks, err := o.st.ListTasks(ctx, store.TaskFilter{ProjectID: projectID})
		if err != nil {
			return nil, err
		}
		for _, t := range tasks {
			if t.Worktree || t.BakeOffID != "" {
				paths = append(paths, filepath.Join(root, t.ID))
			}
		}
	}
	return paths, nil
}

// repoPathInAnotherProject reports whether path lies in a different project's
// folder or worktrees. It is used to refuse a named other-project checkout
// before permission gates that depend on the write's reach, while a folder
// outside every project still meets the full check later.
func (o *Orchestrator) repoPathInAnotherProject(ctx context.Context, project *model.Project, path string) (bool, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return false, nil
	}
	candidates := []string{path}
	if expanded := config.Expand(path); expanded != path {
		candidates = append(candidates, expanded)
	}
	if project != nil {
		own := []string{project.Path, projectRunnerFolder(project)}
		if worktrees, err := o.projectWorktreePaths(ctx, project.ID); err != nil {
			return false, err
		} else {
			own = append(own, worktrees...)
		}
		for _, cand := range candidates {
			for _, root := range own {
				if worktree.Within(root, cand) {
					return false, nil
				}
			}
		}
	}
	projects, err := o.st.ListProjects(ctx, store.ProjectFilter{IncludeArchived: true})
	if err != nil {
		return false, err
	}
	for _, p := range projects {
		if p.ID == projectIDOf(project) {
			continue
		}
		roots := []string{p.Path, projectRunnerFolder(&p)}
		worktrees, err := o.projectWorktreePaths(ctx, p.ID)
		if err != nil {
			return false, err
		}
		roots = append(roots, worktrees...)
		for _, cand := range candidates {
			for _, root := range roots {
				if worktree.Within(root, cand) {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

func projectIDOf(p *model.Project) string {
	if p == nil {
		return ""
	}
	return p.ID
}

// checkCallerRepoPath refuses a repo_path a limited caller may not name: only
// the project's folder (or a folder below it) and the project's worktrees are
// allowed. paths are the spellings to check (the request's raw path and the
// resolved one, which may have expanded ~ or mapped project.Path to the
// project's runner folder). A link in the project counts as the folder it
// leads to. Unrestricted callers may name any folder, as before.
func (o *Orchestrator) checkCallerRepoPath(ctx context.Context, c Caller, project *model.Project, paths ...string) error {
	if !c.limited() {
		return nil
	}
	named := ""
	for _, p := range paths {
		if p = strings.TrimSpace(p); p != "" {
			named = p
			break
		}
	}
	if named == "" {
		return nil
	}
	if project == nil {
		return fmt.Errorf("%w: repo_path %s: a caller limited to some projects must name a project's folder", ErrInvalid, named)
	}
	ok, err := o.callerReachesProject(ctx, c, project.ID)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%w: project %s is not one you reach", ErrInvalid, project.ID)
	}
	roots := []string{project.Path, projectRunnerFolder(project)}
	worktrees, err := o.projectWorktreePaths(ctx, project.ID)
	if err != nil {
		return err
	}
	roots = append(roots, worktrees...)
	for _, raw := range paths {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		candidates := []string{raw}
		if expanded := config.Expand(raw); expanded != raw {
			candidates = append(candidates, expanded)
		}
		for _, cand := range candidates {
			real, ok := realFolder(cand)
			if !ok {
				continue
			}
			for _, root := range roots {
				if realRoot, ok := realFolder(root); ok && worktree.Within(realRoot, real) {
					return nil
				}
			}
		}
	}
	return fmt.Errorf("%w: repo_path %s is not in project %s's folder or its worktrees", ErrInvalid, named, project.Name)
}

// realFolder follows the links in path as far as it exists here: a folder that
// is missing, or that is on a runner, keeps the rest of its name. False means
// a link that leads nowhere, which says nothing about where it would lead.
func realFolder(path string) (string, bool) {
	if strings.TrimSpace(path) == "" {
		return "", false
	}
	rest := ""
	for dir := filepath.Clean(path); ; dir = filepath.Dir(dir) {
		if real, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(real, rest), true
		}
		if _, err := os.Lstat(dir); err == nil {
			return "", false
		}
		if filepath.Dir(dir) == dir {
			return filepath.Clean(path), true
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}

// isParentRepo reports whether repo, resolved for a new task placed at pl, is
// exactly the folder its parent task has, in a project the caller reaches. A
// task keeps its folder when the project gets another one, so its follow-ups
// and subtasks may go on there. A folder below it is not enough, and neither
// is the same path on another machine: that is another folder.
func (o *Orchestrator) isParentRepo(ctx context.Context, in CreateTaskInput, project *model.Project, pl placement, repo string) (bool, error) {
	parentID := strings.TrimSpace(in.ParentID)
	if parentID == "" || project == nil {
		return false, nil
	}
	parent, err := o.st.GetTask(ctx, parentID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	if parent == nil || !sameProject(parent.ProjectID, project.ID) || repo != parent.RepoPath {
		return false, nil
	}
	if pl.runnerID != parent.RunnerID {
		return false, nil
	}
	// A pool's task has no runner until the queue places it.
	unplaced := parent.RunnerPool && parent.RunnerID == ""
	if pl.pool != unplaced || pl.pool && !slices.Equal(pl.labels, parent.RunnerLabels) {
		return false, nil
	}
	return o.callerReachesProject(ctx, in.caller, project.ID)
}
