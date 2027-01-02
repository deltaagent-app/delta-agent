package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

// maxBranchRepos caps how many repositories one branch report reads.
const maxBranchRepos = 8

// checkoutBranchTimeout bounds reading a shared checkout's branch.
const checkoutBranchTimeout = 10 * time.Second

// BranchMergeInput is the payload for POST /api/branches/merge. Base empty
// merges into the repository's default branch.
type BranchMergeInput struct {
	ProjectID string `json:"project_id"`
	// RunnerID names the remote runner the repository is on, empty for
	// this server. The same holds for the other branch inputs.
	RunnerID string `json:"runner_id"`
	Repo     string `json:"repo"`
	Branch   string `json:"branch"`
	Base     string `json:"base"`
}

// BranchPullRequestInput is the payload for POST /api/branches/pr. An empty
// title falls back to the title of the one task that owns the branch, else the
// branch name; a missing body to that task's brief, else empty.
type BranchPullRequestInput struct {
	ProjectID string                       `json:"project_id"`
	RunnerID  string                       `json:"runner_id"`
	Repo      string                       `json:"repo"`
	Branch    string                       `json:"branch"`
	Base      string                       `json:"base"`
	Title     string                       `json:"title"`
	Body      *string                      `json:"body"`
	Provider  string                       `json:"provider"`
	Expected  *worktree.RequestDestination `json:"expected,omitempty"`
}

// BranchCleanupInput is the payload for POST /api/branches/cleanup. It names a
// branch, or for a worktree on a detached HEAD the worktree path, and what to
// remove. Force removes a worktree with uncommitted changes and deletes a
// branch with commits the base lacks.
type BranchCleanupInput struct {
	ProjectID      string `json:"project_id"`
	RunnerID       string `json:"runner_id"`
	Repo           string `json:"repo"`
	Branch         string `json:"branch"`
	Worktree       string `json:"worktree"`
	Base           string `json:"base"`
	RemoveWorktree bool   `json:"remove_worktree"`
	DeleteBranch   bool   `json:"delete_branch"`
	Force          bool   `json:"force"`
}

// BranchCleanupResult reports what a cleanup removed. DeletedHead is the
// commit the deleted branch pointed at: git branch <name> <commit> restores it
// until git garbage-collects unreachable commits.
type BranchCleanupResult struct {
	WorktreeRemoved bool   `json:"worktree_removed"`
	WorktreePath    string `json:"worktree_path,omitempty"`
	BranchDeleted   bool   `json:"branch_deleted"`
	Branch          string `json:"branch,omitempty"`
	DeletedHead     string `json:"deleted_head,omitempty"`
}

// wtRoot is Delta Agent's worktree root, empty when worktrees are off.
func (o *Orchestrator) wtRoot() string {
	if o.wt == nil {
		return ""
	}
	return o.wt.Root
}

// repoKey names a folder on one machine: the path itself on this one, the
// runner's id and the path on a remote runner, so a runner's folder spelled
// like one here is never taken for it.
func repoKey(runnerID, path string) string {
	if runnerID == "" {
		return path
	}
	return runnerID + "\x00" + path
}

// branchRepo is one repository of a project's branches view: its main
// checkout on one machine (RunnerID "" for this one). err, when set, is why
// it cannot be read (its runner is away or too old).
type branchRepo struct {
	RunnerID string
	Path     string
	err      error
}

// key is the repository's repoKey.
func (r branchRepo) key() string { return repoKey(r.RunnerID, r.Path) }

// branchScope is what the branches view reads of a project: its
// repositories, the runs of its tasks that recorded a branch, and the git of
// each machine they are on.
type branchScope struct {
	repos []branchRepo
	runs  []store.BranchRun
	// dirs maps the repoKey of every task folder read to the repoKey of its
	// main checkout ("" when it is no longer a repository, or its machine
	// cannot be asked), and every main checkout to itself.
	dirs map[string]string
	// gits are the machines' gits by runner id ("" for this one); a runner
	// that is away or too old is in errs instead.
	gits map[string]*taskGit
	errs map[string]error
}

// git returns the git of a machine of the scope.
func (s *branchScope) git(o *Orchestrator, runnerID string) (*taskGit, error) {
	if g, ok := s.gits[runnerID]; ok {
		return g, nil
	}
	if err, ok := s.errs[runnerID]; ok {
		return nil, err
	}
	g, err := o.machineGit(runnerID, "the branches view")
	if err != nil {
		s.errs[runnerID] = err
		return nil, err
	}
	s.gits[runnerID] = g
	return g, nil
}

// projectRepos resolves the repositories of a project: the one holding its
// working directory first (on this server, or on its runner, or on each
// connected runner of its pool that has it), then those its tasks' branches
// were recorded in, each on the machine the task ran on. Each is
// named by its main checkout. A runner that is away or too old to be asked
// gets one row that says so.
func (o *Orchestrator) projectRepos(ctx context.Context, projectID string) (*model.Project, *branchScope, error) {
	project, err := o.getProject(ctx, projectID)
	if err != nil {
		return nil, nil, err
	}
	if project.Path == "" {
		return nil, nil, fmt.Errorf("%w: project %s has no working directory", ErrInvalid, projectID)
	}
	runs, err := o.st.ListBranchRuns(ctx, projectID)
	if err != nil {
		return nil, nil, err
	}
	scope := &branchScope{runs: runs, dirs: map[string]string{}, gits: map[string]*taskGit{}, errs: map[string]error{}}
	// Runners already given a row that says they cannot be read.
	refused := map[string]bool{}
	add := func(runnerID, dir string, keepMissing bool) {
		key := repoKey(runnerID, dir)
		if _, seen := scope.dirs[key]; seen {
			return
		}
		g, err := scope.git(o, runnerID)
		if err != nil {
			scope.dirs[key] = ""
			if !refused[runnerID] && len(scope.repos) < maxBranchRepos {
				refused[runnerID] = true
				scope.repos = append(scope.repos, branchRepo{RunnerID: runnerID, Path: dir, err: err})
			}
			return
		}
		main, err := g.MainCheckout(ctx, dir)
		if err != nil {
			scope.dirs[key] = ""
			if keepMissing {
				scope.repos = append(scope.repos, branchRepo{RunnerID: runnerID, Path: dir})
			}
			return
		}
		mainKey := repoKey(runnerID, main)
		scope.dirs[key] = mainKey
		scope.dirs[mainKey] = mainKey
		for _, r := range scope.repos {
			if r.key() == mainKey {
				return
			}
		}
		if len(scope.repos) < maxBranchRepos {
			scope.repos = append(scope.repos, branchRepo{RunnerID: runnerID, Path: main})
		}
	}
	switch {
	case project.RunnerID != "":
		folder := projectRunnerFolder(project)
		if rc := o.runnerConn(project.RunnerID); rc != nil {
			if root, ok := expandRunnerHome(folder, rc.hello.Home); ok {
				folder = root
			}
		}
		add(project.RunnerID, folder, true)
	case project.RunnerPool:
		// Each connected runner of the pool has a checkout of its own; one
		// without the folder has nothing to list.
		folder := projectRunnerFolder(project)
		for _, rc := range o.projectRunnerConns(ctx, project) {
			if root, ok := expandRunnerHome(folder, rc.hello.Home); ok {
				add(rc.id, root, false)
			}
		}
	default:
		add("", project.Path, true)
	}
	for _, r := range runs {
		add(r.Run.RunnerID, r.RepoPath, false)
	}
	return project, scope, nil
}

// projectRepo checks that repo is one of the project's repositories on the
// machine runnerID names ("" for this one) and returns it with the scope it
// was found in and its machine's git. An empty repo is the project's first
// repository on that machine (or, with runnerID empty too, its first).
func (o *Orchestrator) projectRepo(ctx context.Context, projectID, runnerID, repo string) (branchRepo, *branchScope, *taskGit, error) {
	if strings.TrimSpace(projectID) == "" {
		return branchRepo{}, nil, nil, fmt.Errorf("%w: project_id is required", ErrInvalid)
	}
	_, scope, err := o.projectRepos(ctx, projectID)
	if err != nil {
		return branchRepo{}, nil, nil, err
	}
	repo, runnerID = strings.TrimSpace(repo), strings.TrimSpace(runnerID)
	for _, r := range scope.repos {
		if repo == "" && runnerID == "" {
			// The first repository, wherever it is.
			runnerID = r.RunnerID
		}
		if r.RunnerID != runnerID || (repo != "" && r.Path != repo) {
			continue
		}
		if r.err != nil {
			return branchRepo{}, nil, nil, r.err
		}
		if scope.dirs[r.key()] == "" {
			// The project folder itself is not (or no longer) a repository.
			return branchRepo{}, nil, nil, fmt.Errorf("%w: %s is not a git checkout", worktree.ErrNotRepository, r.Path)
		}
		g, err := scope.git(o, r.RunnerID)
		if err != nil {
			return branchRepo{}, nil, nil, err
		}
		return r, scope, g, nil
	}
	where := ""
	if runnerID != "" {
		where = " on runner " + o.runnerName(ctx, runnerID)
	}
	return branchRepo{}, nil, nil, fmt.Errorf("%w: %s is not a repository of project %s%s", ErrInvalid, repo, projectID, where)
}

// branchOwners are the tasks that worked on branch in the repository whose
// repoKey is repo, newest run first, one row per task.
func branchOwners(runs []store.BranchRun, dirs map[string]string, repo, branch string) []store.BranchRun {
	out := []store.BranchRun{}
	seen := map[string]bool{}
	for _, r := range runs {
		if dirs[repoKey(r.Run.RunnerID, r.RepoPath)] != repo || seen[r.TaskID] {
			continue
		}
		name := r.Run.Branch
		if name == "" {
			name = r.Run.CheckoutBranch
		}
		if name != branch {
			continue
		}
		seen[r.TaskID] = true
		out = append(out, r)
	}
	return out
}

// ProjectBranches lists the local branches and worktrees of a project's
// repositories, compared with base (each repository's default branch when
// empty or missing there), with the tasks that worked on each. A
// repository on a remote runner is read there.
func (o *Orchestrator) ProjectBranches(ctx context.Context, projectID, base string) (*model.BranchReport, error) {
	_, scope, err := o.projectRepos(ctx, projectID)
	if err != nil {
		return nil, err
	}
	return o.branchReport(ctx, projectID, base, scope), nil
}

// branchReport is ProjectBranches for repositories projectRepos resolved.
func (o *Orchestrator) branchReport(ctx context.Context, projectID, base string, scope *branchScope) *model.BranchReport {
	report := &model.BranchReport{ProjectID: projectID, Repos: []model.RepoBranches{}}
	names := map[string]string{}
	for _, repo := range scope.repos {
		runner := ""
		if repo.RunnerID != "" {
			if _, ok := names[repo.RunnerID]; !ok {
				names[repo.RunnerID] = o.runnerName(ctx, repo.RunnerID)
			}
			runner = names[repo.RunnerID]
		}
		failed := func(msg string) {
			report.Repos = append(report.Repos, model.RepoBranches{
				Path: repo.Path, RunnerID: repo.RunnerID, Runner: runner,
				LocalBranches: []string{}, Branches: []model.GitBranch{}, Error: msg,
			})
		}
		if repo.err != nil {
			failed(repo.err.Error())
			continue
		}
		if scope.dirs[repo.key()] == "" {
			failed(fmt.Sprintf("%s is not a git checkout", repo.Path))
			continue
		}
		g, err := scope.git(o, repo.RunnerID)
		if err != nil {
			failed(err.Error())
			continue
		}
		repoBase := strings.TrimSpace(base)
		listing, err := g.ListBranches(ctx, repo.Path, repoBase)
		if err != nil && repoBase != "" && errors.Is(err, worktree.ErrBranchMissing) {
			// The base asked for exists in another repository of the project.
			listing, err = g.ListBranches(ctx, repo.Path, "")
		}
		if err != nil {
			failed(err.Error())
			continue
		}
		listing.RunnerID, listing.Runner = repo.RunnerID, runner
		if listing.LocalBranches == nil {
			listing.LocalBranches = []string{}
		}
		if listing.Branches == nil {
			listing.Branches = []model.GitBranch{}
		}
		for i := range listing.Branches {
			attachTasks(&listing.Branches[i], scope.runs, scope.dirs, repo.key())
		}
		report.Repos = append(report.Repos, *listing)
	}
	return report
}

// attachTasks fills a listed branch's tasks and latest request URL. repo is
// the repository's repoKey. A detached worktree is matched to the worktree
// task that recorded its path.
func attachTasks(b *model.GitBranch, runs []store.BranchRun, dirs map[string]string, repo string) {
	seen := map[string]bool{}
	for _, r := range runs {
		if dirs[repoKey(r.Run.RunnerID, r.RepoPath)] != repo || seen[r.TaskID] {
			continue
		}
		// A task waiting to continue a detached worktree records only its path.
		isolated := r.Run.Branch != "" || r.Run.WorktreePath != ""
		switch {
		case b.Name != "" && isolated && r.Run.Branch == b.Name:
		case b.Name != "" && !isolated && r.Run.CheckoutBranch == b.Name:
		case b.Name == "" && isolated && b.Checkout != nil && r.Run.WorktreePath != "" &&
			worktree.Within(r.Run.WorktreePath, b.Checkout.Path) && worktree.Within(b.Checkout.Path, r.Run.WorktreePath):
		default:
			continue
		}
		seen[r.TaskID] = true
		b.Tasks = append(b.Tasks, model.BranchTask{
			ID: r.TaskID, Title: r.TaskTitle, Status: r.TaskStatus, RunID: r.Run.ID,
			Isolated: isolated, IssueID: r.TaskIssueID,
		})
		if b.PRURL == "" && r.Run.PRURL != "" {
			b.PRURL = r.Run.PRURL
		}
	}
}

// taskBranchRef is the branch a task worked on and the run that recorded it.
type taskBranchRef struct {
	Run      model.Run
	Branch   string
	Isolated bool
	// Base is the worktree's recorded base branch. For a shared checkout it is
	// the delegating task's branch (subtaskBase), or empty for the
	// repository's default branch.
	Base string
}

// taskBranch finds the branch a task worked on: its worktree branch, or the
// branch its shared checkout had checked out (the latest run that recorded
// one). ErrNoBranch when there is none.
func (o *Orchestrator) taskBranch(ctx context.Context, taskID string) (*model.Task, *taskBranchRef, error) {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	if task == nil {
		return nil, nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	runs, err := o.st.ListRuns(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	if len(runs) == 0 {
		return nil, nil, fmt.Errorf("%w: task %s has not started, so it has no branch", ErrNoBranch, taskID)
	}
	ref := workBranch(runs)
	if ref == nil {
		if runs[len(runs)-1].WorktreePath != "" {
			return nil, nil, fmt.Errorf("%w: task %s has no branch", ErrNoBranch, taskID)
		}
		return nil, nil, fmt.Errorf("%w: task %s ran in the shared checkout on a detached HEAD or outside git, so it has no branch",
			ErrNoBranch, taskID)
	}
	if !ref.Isolated {
		if ref.Base, err = o.subtaskBase(ctx, *task); err != nil {
			return nil, nil, err
		}
	}
	return task, ref, nil
}

// workBranch is the branch a task's runs (oldest first) worked on: the latest
// run's worktree branch, or the newest one recorded for a shared checkout. Nil
// when there is none. A shared checkout's Base is left empty.
func workBranch(runs []model.Run) *taskBranchRef {
	if len(runs) == 0 {
		return nil
	}
	latest := runs[len(runs)-1]
	if latest.WorktreePath != "" || latest.Branch != "" {
		if strings.TrimSpace(latest.Branch) == "" {
			return nil
		}
		return &taskBranchRef{Run: latest, Branch: latest.Branch, Isolated: true, Base: latest.BaseBranch}
	}
	for i := len(runs) - 1; i >= 0; i-- {
		if b := strings.TrimSpace(runs[i].CheckoutBranch); b != "" {
			return &taskBranchRef{Run: runs[i], Branch: b}
		}
	}
	return nil
}

// taskMergeBase is the branch a task's branch is merged into: the requested
// one, else a worktree's recorded base (or, when that was a detached HEAD, the
// main checkout's branch), else for a shared checkout the delegating task's
// branch or the repository's default branch. A shared checkout task that ran
// on the default branch or on the base itself has nothing to merge. g is the
// git of the task's machine.
func taskMergeBase(ctx context.Context, g *taskGit, task model.Task, ref *taskBranchRef, requested string) (string, error) {
	if base := strings.TrimSpace(requested); base != "" {
		return base, nil
	}
	if ref.Isolated {
		if ref.Base != "" && ref.Base != "HEAD" {
			return ref.Base, nil
		}
		main, err := g.MainCheckout(ctx, task.RepoPath)
		if err != nil {
			return "", err
		}
		if current := g.CheckedOutBranch(ctx, main); current != "" {
			return current, nil
		}
		return "", conflict("repository is in detached HEAD state; check out the branch to merge into first")
	}
	base, err := g.DefaultBranch(ctx, task.RepoPath)
	if err != nil {
		return "", err
	}
	if ref.Base != "" && ref.Branch != base {
		base = ref.Base
	}
	if base == ref.Branch {
		return "", fmt.Errorf("%w: task %s ran on %s, the base branch itself, so there is nothing to merge",
			ErrNoBranch, task.ID, base)
	}
	return base, nil
}

// TaskBranch reports the branch a task worked on, compared with the branch it
// would be merged into. The repository is read on the task's machine: this
// one, or its runner.
func (o *Orchestrator) TaskBranch(ctx context.Context, taskID string) (*model.TaskBranch, error) {
	task, ref, err := o.taskBranch(ctx, taskID)
	if err != nil {
		return nil, err
	}
	o.showCommits(ctx, *task)
	g, err := o.gitFor(*task)
	if err != nil {
		return nil, err
	}
	base, err := taskMergeBase(ctx, g, *task, ref, "")
	if err != nil {
		return nil, err
	}
	listing, branch, err := g.BranchStatus(ctx, task.RepoPath, ref.Branch, base)
	if err != nil {
		if errors.Is(err, worktree.ErrBranchMissing) && listing != nil {
			return nil, fmt.Errorf("%w: branch %s no longer exists", ErrNotFound, ref.Branch)
		}
		return nil, err
	}
	runs := []store.BranchRun{}
	repo := repoKey(task.RunnerID, listing.Path)
	dirs := map[string]string{repoKey(task.RunnerID, task.RepoPath): repo}
	if task.ProjectID != "" {
		if rows, err := o.st.ListBranchRuns(ctx, task.ProjectID); err == nil {
			for _, r := range rows {
				// Only tasks on the same machine share its repository.
				if r.Run.RunnerID != task.RunnerID {
					continue
				}
				runs = append(runs, r)
				key := repoKey(r.Run.RunnerID, r.RepoPath)
				if _, ok := dirs[key]; ok {
					continue
				}
				main, err := g.MainCheckout(ctx, r.RepoPath)
				if err != nil {
					dirs[key] = ""
					continue
				}
				dirs[key] = repoKey(r.Run.RunnerID, main)
			}
		}
	}
	attachTasks(branch, runs, dirs, repo)
	if len(branch.Tasks) == 0 {
		branch.Tasks = append(branch.Tasks, model.BranchTask{
			ID: task.ID, Title: task.Title, Status: task.Status, RunID: ref.Run.ID,
			Isolated: ref.Isolated, IssueID: task.IssueID,
		})
	}
	if branch.PRURL == "" {
		branch.PRURL = ref.Run.PRURL
	}
	return &model.TaskBranch{
		Repo: listing.Path, Base: listing.Base, Isolated: ref.Isolated, Branch: *branch,
		BaseCheckout: listing.BaseCheckout,
	}, nil
}

// liveRunsIn counts the live runs on one machine (runnerID, "" for this one)
// working in checkout: a worktree run inside it, or a shared-checkout run
// whose task's folder is inside it. exclude names tasks whose runs do not
// count.
func (o *Orchestrator) liveRunsIn(ctx context.Context, runnerID, checkout string, exclude ...string) (int, error) {
	dirs, err := o.liveDirs(ctx, runnerID, exclude)
	if err != nil {
		return 0, err
	}
	return countLiveIn(dirs, checkout), nil
}

// mergeGuard refuses a merge into a checkout an agent on the same machine is
// still working in: the merge would change files under it. exclude are the
// merging task(s). A runner's merge is guarded there (taskGit.MergeInto).
func (o *Orchestrator) mergeGuard(ctx context.Context, runnerID string, exclude []string) func(worktree.Checkout) error {
	return func(c worktree.Checkout) error {
		live, err := o.liveRunsIn(ctx, runnerID, c.Path, exclude...)
		if err != nil {
			return err
		}
		if live > 0 {
			where := "repository"
			if !c.Main {
				where = "worktree " + c.Path
			}
			return conflict("%s has %d live task(s); stop them before merging into %s", where, live, c.Branch)
		}
		return nil
	}
}

// refuseActiveOwners refuses an action on a branch a task is still working on.
func refuseActiveOwners(owners []store.BranchRun, action string) error {
	for _, r := range owners {
		if r.TaskStatus.Active() || r.TaskStatus == model.TaskQueued {
			return conflict("task %s (%s) is still working on this branch; stop it or let its turn settle before %s",
				r.TaskID, r.TaskTitle, action)
		}
	}
	return nil
}

func mergeResult(branch, base string, out *worktree.MergeOutcome) *MergeResult {
	return &MergeResult{
		Merged: true, Branch: branch, BaseBranch: base, Commit: out.Commit,
		Method: out.Method, Checkout: out.Checkout, AlreadyMerged: out.AlreadyMerged,
	}
}

// MergeBranch merges a project branch into base from the branches view. It is
// a human gate like a task merge. Tasks that worked on the branch get a
// branch.merged timeline row.
func (o *Orchestrator) MergeBranch(ctx context.Context, in BranchMergeInput) (*MergeResult, error) {
	ref, scope, g, err := o.projectRepo(ctx, in.ProjectID, in.RunnerID, in.Repo)
	if err != nil {
		return nil, err
	}
	repo := ref.Path
	branch := strings.TrimSpace(in.Branch)
	if branch == "" {
		return nil, fmt.Errorf("%w: branch is required", ErrInvalid)
	}
	base := strings.TrimSpace(in.Base)
	if base == "" {
		if base, err = g.DefaultBranch(ctx, repo); err != nil {
			return nil, err
		}
	}
	owners := branchOwners(scope.runs, scope.dirs, ref.key(), branch)
	if err := refuseActiveOwners(owners, "merging"); err != nil {
		return nil, err
	}
	ownerIDs := make([]string, 0, len(owners))
	for _, r := range owners {
		ownerIDs = append(ownerIDs, r.TaskID)
	}
	// The guard counts the live tasks on the repository's machine only.
	out, err := g.MergeInto(ctx, repo, branch, base, ownerIDs)
	if err != nil {
		return nil, err
	}
	if !out.AlreadyMerged {
		for _, r := range owners {
			o.timeline(ctx, r.TaskID, r.Run.ID, "branch.merged", map[string]any{
				"branch": branch, "base_branch": base, "commit": out.Commit, "method": out.Method,
			})
			o.publish(events.TaskUpdated, r.TaskID, r.Run.ID, 0)
		}
	}
	return mergeResult(branch, base, out), nil
}

// BranchPullRequestTarget reports what opening a request for a project branch
// would use, with the CLIs installed on the repository's machine. Read-only.
func (o *Orchestrator) BranchPullRequestTarget(ctx context.Context, projectID, runnerID, repo, branch, base string) (*worktree.PullRequestTarget, error) {
	ref, _, g, err := o.projectRepo(ctx, projectID, runnerID, repo)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(branch) == "" {
		return nil, fmt.Errorf("%w: branch is required", ErrInvalid)
	}
	return g.requestTarget(ctx, projectID, ref.Path, strings.TrimSpace(branch), strings.TrimSpace(base))
}

// OpenBranchPullRequest publishes a project branch. A human gate, like the task one.
func (o *Orchestrator) OpenBranchPullRequest(ctx context.Context, in BranchPullRequestInput) (*worktree.PullRequest, error) {
	provider, ok := worktree.ParseProvider(in.Provider)
	if !ok {
		return nil, fmt.Errorf("%w: unknown request provider %q", ErrInvalid, in.Provider)
	}
	ref, scope, g, err := o.projectRepo(ctx, in.ProjectID, in.RunnerID, in.Repo)
	if err != nil {
		return nil, err
	}
	repo := ref.Path
	branch := strings.TrimSpace(in.Branch)
	if branch == "" {
		return nil, fmt.Errorf("%w: branch is required", ErrInvalid)
	}
	owners := branchOwners(scope.runs, scope.dirs, ref.key(), branch)
	if err := refuseActiveOwners(owners, "opening a request"); err != nil {
		return nil, err
	}
	title, body := strings.TrimSpace(in.Title), ""
	if len(owners) == 1 {
		if task, err := o.st.GetTask(ctx, owners[0].TaskID); err == nil && task != nil {
			if title == "" {
				title = strings.TrimSpace(task.Title)
			}
			body = task.Prompt
		}
	}
	if title == "" {
		title = branch
	}
	if in.Body != nil {
		body = *in.Body
	}
	// The push and the provider's CLI run, signed in, on the repository's
	// machine.
	pr, err := g.openProjectRequest(ctx, in.ProjectID, worktree.PullRequestInput{
		Repo:       repo,
		Worktree:   g.branchCheckoutPath(ctx, repo, branch),
		Branch:     branch,
		BaseBranch: strings.TrimSpace(in.Base),
		Title:      title,
		Body:       body,
		Provider:   provider,
		Expected:   in.Expected,
	})
	if err != nil {
		return nil, err
	}
	for _, r := range owners {
		if r.Run.ID == "" {
			// A task waiting to continue the branch has no run to record it on.
			continue
		}
		if err := o.st.SetRunPRURL(ctx, r.Run.ID, pr.URL); err != nil {
			o.log.Warn("request: save url", "task", r.TaskID, "run", r.Run.ID, "url", pr.URL, "err", err)
		}
		o.timeline(ctx, r.TaskID, r.Run.ID, "pr.opened", map[string]any{
			"url": pr.URL, "provider": pr.Provider, "branch": pr.Branch, "remote": pr.Remote,
			"base_branch": pr.Base, "existing": pr.Existing,
		})
		o.publish(events.TaskUpdated, r.TaskID, r.Run.ID, 0)
	}
	return pr, nil
}

// CleanupBranch removes a branch's worktree, deletes the branch, or both. The
// main checkout is never removed and the base branch never deleted. A worktree
// an agent still runs in, or a branch a live task owns, is refused; a dirty
// worktree or an unmerged branch needs force.
func (o *Orchestrator) CleanupBranch(ctx context.Context, in BranchCleanupInput) (*BranchCleanupResult, error) {
	if !in.RemoveWorktree && !in.DeleteBranch {
		return nil, fmt.Errorf("%w: choose remove_worktree, delete_branch or both", ErrInvalid)
	}
	ref, scope, g, err := o.projectRepo(ctx, in.ProjectID, in.RunnerID, in.Repo)
	if err != nil {
		return nil, err
	}
	return o.cleanupBranch(ctx, g, ref, scope, in)
}

// cleanupBranch is CleanupBranch in ref, one of the project's main
// checkouts, with g its machine's git. On an error after the worktree was
// removed, the result says so beside the error.
func (o *Orchestrator) cleanupBranch(ctx context.Context, g *taskGit, ref branchRepo, scope *branchScope, in BranchCleanupInput) (*BranchCleanupResult, error) {
	var err error
	repo := ref.Path
	branch := strings.TrimSpace(in.Branch)
	path := strings.TrimSpace(in.Worktree)
	if branch == "" && (in.DeleteBranch || path == "") {
		return nil, fmt.Errorf("%w: branch is required", ErrInvalid)
	}
	base := strings.TrimSpace(in.Base)
	if base == "" {
		if base, err = g.DefaultBranch(ctx, repo); err != nil {
			return nil, err
		}
	}
	checkouts, err := g.Checkouts(ctx, repo)
	if err != nil {
		return nil, err
	}
	var target *worktree.Checkout
	for i := range checkouts {
		c := checkouts[i]
		if (branch != "" && c.Branch == branch) || (branch == "" && path != "" &&
			worktree.Within(c.Path, path) && worktree.Within(path, c.Path)) {
			target = &checkouts[i]
			break
		}
	}

	// Owners: tasks that recorded this branch, or for a detached worktree the
	// task whose run recorded that path.
	var owners []store.BranchRun
	if branch != "" {
		owners = branchOwners(scope.runs, scope.dirs, ref.key(), branch)
	} else if target != nil {
		seen := map[string]bool{}
		for _, r := range scope.runs {
			if !seen[r.TaskID] && r.Run.WorktreePath != "" && r.Run.RunnerID == ref.RunnerID &&
				worktree.Within(r.Run.WorktreePath, target.Path) && worktree.Within(target.Path, r.Run.WorktreePath) {
				seen[r.TaskID] = true
				owners = append(owners, r)
			}
		}
	}
	for _, r := range owners {
		live, err := o.st.LatestRun(ctx, r.TaskID)
		if err != nil {
			return nil, err
		}
		if r.TaskStatus.Active() || r.TaskStatus == model.TaskQueued || (live != nil && live.Status != model.RunEnded) {
			return nil, conflict("task %s (%s) still has a live run on this branch; stop it before cleaning up",
				r.TaskID, r.TaskTitle)
		}
	}

	// Refuse a branch deletion before anything is removed, so a refused
	// cleanup changes nothing.
	if in.DeleteBranch {
		if branch == base {
			return nil, fmt.Errorf("%w: %s is the base branch and is never deleted", worktree.ErrSameBranch, branch)
		}
		if target != nil && (target.Main || !in.RemoveWorktree) {
			return nil, fmt.Errorf("%w: %s is checked out at %s; switch that checkout to another branch first",
				worktree.ErrCheckedOut, branch, target.Path)
		}
		if !in.Force {
			ahead, err := g.UnmergedCommits(ctx, repo, branch, base)
			if err != nil {
				return nil, err
			}
			if ahead > 0 {
				return nil, fmt.Errorf("%w: %s has %d commit(s) that %s lacks; deleting it discards them (pass force:true)",
					worktree.ErrUnmerged, branch, ahead, base)
			}
		}
	}

	res := &BranchCleanupResult{Branch: branch}
	defer func() {
		if res.WorktreeRemoved || res.BranchDeleted {
			for _, r := range owners {
				o.publish(events.TaskUpdated, r.TaskID, r.Run.ID, 0)
			}
		}
	}()
	if in.RemoveWorktree {
		if target == nil {
			return nil, fmt.Errorf("%w: %s is not checked out in a worktree", ErrNotFound, firstNonEmpty(branch, path))
		}
		if target.Main {
			return nil, conflict("%s is the repository's main checkout, which cleanup never removes", target.Path)
		}
		live, err := o.liveRunsIn(ctx, ref.RunnerID, target.Path)
		if err != nil {
			return nil, err
		}
		if live > 0 {
			return nil, conflict("worktree %s has %d live task(s); stop them before removing it", target.Path, live)
		}
		removed, err := g.RemoveCheckout(ctx, repo, target.Path, in.Force)
		if err != nil {
			if errors.Is(err, worktree.ErrInspection) {
				return nil, fmt.Errorf("%w; restore access to the worktree path and retry cleanup", err)
			}
			if !in.Force && errors.Is(err, worktree.ErrDirty) {
				return nil, fmt.Errorf("%w: worktree %s has uncommitted changes; pass force:true to remove it", worktree.ErrDirty, target.Path)
			}
			return nil, err
		}
		res.WorktreeRemoved = removed
		res.WorktreePath = target.Path
		if removed {
			for _, r := range owners {
				o.timeline(ctx, r.TaskID, r.Run.ID, "worktree.removed", map[string]any{
					"path": target.Path, "force": in.Force,
				})
			}
		}
	}
	if in.DeleteBranch {
		head, err := g.DeleteBranch(ctx, repo, branch, base, in.Force)
		if err != nil {
			return res, err
		}
		res.BranchDeleted = true
		res.DeletedHead = head
		for _, r := range owners {
			o.timeline(ctx, r.TaskID, r.Run.ID, "branch.deleted", map[string]any{
				"branch": branch, "head": head, "base_branch": base, "force": in.Force,
			})
		}
	}
	return res, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// recordCheckoutBranch stores the branch a shared-checkout run's checkout has
// checked out, when it changed. It runs at start and after each settled turn,
// so a branch the agent switched to is the one the task is merged from. A
// detached HEAD or a folder outside git keeps what was recorded.
func (o *Orchestrator) recordCheckoutBranch(ctx context.Context, task model.Task, run *model.Run) {
	if run == nil || run.WorktreePath != "" || run.Branch != "" {
		return
	}
	bctx, cancel := context.WithTimeout(ctx, checkoutBranchTimeout)
	branch := o.checkedOutBranchFor(bctx, task)
	cancel()
	if branch == "" || branch == run.CheckoutBranch {
		return
	}
	if err := o.st.SetRunCheckoutBranch(ctx, run.ID, branch); err != nil {
		o.log.Debug("checkout branch: save", "task", task.ID, "run", run.ID, "err", err)
		return
	}
	run.CheckoutBranch = branch
}

// refreshCheckoutBranch is recordCheckoutBranch for a run whose turn just
// settled or ended. It loads what it needs, so it can run off the caller's
// goroutine; Close ends it.
func (o *Orchestrator) refreshCheckoutBranch(taskID, runID string) {
	ctx, cancel := context.WithTimeout(o.schedCtx, checkoutBranchTimeout)
	defer cancel()
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil || task == nil {
		return
	}
	var run *model.Run
	if runID != "" {
		run, err = o.st.GetRun(ctx, runID)
	} else {
		run, err = o.st.LatestRun(ctx, taskID)
	}
	if err != nil || run == nil {
		return
	}
	before := run.CheckoutBranch
	o.recordCheckoutBranch(ctx, *task, run)
	if run.CheckoutBranch != before {
		o.publish(events.TaskUpdated, taskID, run.ID, 0)
	}
}
