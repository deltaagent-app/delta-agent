package orchestrator

import (
	"context"
	"errors"
	"fmt"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/projectfs"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/worktree"
)

// projectPlace is where a project's working directory is: Root on this
// machine, or on its remote runner (rc) when the project runs there.
type projectPlace struct {
	Root     string
	RunnerID string
	rc       *runnerConn
}

// ProjectTree lists one folder of a project's working directory for the file
// pane. rel is relative to the project root; "" is the root. Reads are
// confined to the root by projectfs, so links and ".." cannot leave it. A
// project on a remote runner is read there, through the same code.
func (o *Orchestrator) ProjectTree(ctx context.Context, projectID, rel string) (*projectfs.Listing, error) {
	place, err := o.projectFilesPlace(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if place.rc != nil {
		var listing projectfs.Listing
		if err := place.rc.call(ctx, runnerapi.PathFSList, runnerapi.FSRequest{Root: place.Root, Path: rel}, &listing); err != nil {
			return nil, projectFSError(runnerGitError(err))
		}
		return &listing, nil
	}
	listing, err := projectfs.List(place.Root, rel)
	if err != nil {
		return nil, projectFSError(err)
	}
	return listing, nil
}

// ProjectFile reads one file of a project's working directory for the file
// viewer. A file that is not UTF-8 text returns its metadata with Text false
// and no content.
func (o *Orchestrator) ProjectFile(ctx context.Context, projectID, rel string) (*projectfs.File, error) {
	place, err := o.projectFilesPlace(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if place.rc != nil {
		var file projectfs.File
		if err := place.rc.call(ctx, runnerapi.PathFSRead, runnerapi.FSRequest{Root: place.Root, Path: rel}, &file); err != nil {
			return nil, projectFSError(runnerGitError(err))
		}
		return &file, nil
	}
	file, err := projectfs.Read(place.Root, rel)
	if err != nil {
		return nil, projectFSError(err)
	}
	return file, nil
}

// ProjectGitStatus reports the git state of a project's working directory so
// the file pane can colour changed, untracked and ignored paths. A project
// folder outside git returns Git false rather than an error.
func (o *Orchestrator) ProjectGitStatus(ctx context.Context, projectID string) (*model.GitStatus, error) {
	place, err := o.projectFilesPlace(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if place.rc != nil {
		var status model.GitStatus
		if err := place.rc.callWithin(ctx, runnerGitTimeout, runnerapi.PathGitStatus, runnerapi.RepoRequest{Repo: place.Root}, &status); err != nil {
			return nil, runnerGitError(err)
		}
		return &status, nil
	}
	return worktree.Status(ctx, place.Root)
}

// projectFilesPlace is where the files pane reads a project: its folder
// here, or the checkout on its runner (runner_path, else the same path; "~"
// is the runner's home), read there. A project on a pool is read on a
// connected runner of the pool that has the folder.
func (o *Orchestrator) projectFilesPlace(ctx context.Context, projectID string) (*projectPlace, error) {
	project, err := o.getProject(ctx, projectID)
	if err != nil {
		return nil, err
	}
	if project.Path == "" {
		return nil, fmt.Errorf("%w: project %s has no working directory", ErrInvalid, projectID)
	}
	if project.RunnerID == "" && !project.RunnerPool {
		return &projectPlace{Root: project.Path}, nil
	}
	folder := projectRunnerFolder(project)
	if project.RunnerPool {
		return o.poolFilesPlace(ctx, project, folder)
	}
	rc, err := o.reviewRunner(project.RunnerID, "the files pane")
	if err != nil {
		return nil, err
	}
	root, ok := expandRunnerHome(folder, rc.hello.Home)
	if !ok {
		return nil, fmt.Errorf("%w: the project's folder %s is not a full path on runner %s", ErrInvalid, folder, o.runnerName(ctx, project.RunnerID))
	}
	return &projectPlace{Root: root, RunnerID: project.RunnerID, rc: rc}, nil
}

// poolFilesPlace picks the runner the files pane reads a pooled project on:
// the first connected runner of its pool (in the runner list's order) that can serve the pane
// and has the folder.
func (o *Orchestrator) poolFilesPlace(ctx context.Context, project *model.Project, folder string) (*projectPlace, error) {
	conns := o.projectRunnerConns(ctx, project)
	if len(conns) == 0 {
		return nil, &RunnerOfflineError{Message: fmt.Sprintf("no runner of the project's pool (%s) is connected", poolWords(project.RunnerLabels))}
	}
	var refused error
	for _, conn := range conns {
		rc, err := o.reviewRunner(conn.id, "the files pane")
		if err != nil {
			refused = err
			continue
		}
		root, ok := expandRunnerHome(folder, rc.hello.Home)
		if !ok {
			continue
		}
		if exists, _, err := o.runnerFolder(ctx, rc.id, root); err != nil || !exists {
			continue
		}
		return &projectPlace{Root: root, RunnerID: rc.id, rc: rc}, nil
	}
	if refused != nil {
		return nil, refused
	}
	return nil, fmt.Errorf("%w: no connected runner of the project's pool has the folder %s", ErrNotFound, folder)
}

// projectCheckoutPlace is the work tree the project checkout's actions
// (switch, fetch, pull) act on, with its machine's git: the project's
// folder here, or the checkout the files pane reads on its runner (one of
// its pool's), acted on there.
func (o *Orchestrator) projectCheckoutPlace(ctx context.Context, projectID string) (*projectPlace, *taskGit, error) {
	place, err := o.projectFilesPlace(ctx, projectID)
	if err != nil {
		return nil, nil, err
	}
	g, err := o.machineGit(place.RunnerID, "switching, fetching or pulling the project's branch")
	if err != nil {
		return nil, nil, err
	}
	return place, g, nil
}

// projectFSError maps the projectfs sentinels onto the API's error classes.
func projectFSError(err error) error {
	switch {
	case errors.Is(err, projectfs.ErrNotFound):
		return fmt.Errorf("%w: %v", ErrNotFound, err)
	case errors.Is(err, projectfs.ErrInvalidPath),
		errors.Is(err, projectfs.ErrOutside),
		errors.Is(err, projectfs.ErrNotDir),
		errors.Is(err, projectfs.ErrNotFile),
		errors.Is(err, projectfs.ErrUnreadable):
		return fmt.Errorf("%w: %v", ErrInvalid, err)
	default:
		return err
	}
}
