package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/worktree"
)

var (
	listMergeRequestsAction = agentAction{
		name: "list_merge_requests", area: areaGit,
		description: "Lists open pull or merge requests in a project's Git repository, including drafts and requests opened outside Delta Agent. Shows pipeline, review, conflicts, merge blocks and linked tasks. A Git host failure is reported separately from an empty list. Use list_branches to identify a different project repository.",
		input:       gitRepoInput(true), read: readMergeRequests,
	}
	listBranchesAction = agentAction{
		name: "list_branches", area: areaGit,
		description: "Lists local branches and detached worktrees of a project, linked task ids, whether the local default branch has their changes, ahead and behind counts against it, push state from local remote-tracking refs, and which branches and worktrees are cleanup candidates. Can select one repository and runner.",
		input:       gitRepoInput(true), read: readGitBranches,
	}
	getCheckoutStatusAction = agentAction{
		name: "get_checkout_status", area: areaGit,
		description: "Reads a project repository's main checkout: current branch, whether it is clean (including untracked files), busy tasks, ahead and behind as of the last fetch, and live upstream state when Git can read it. This does not fetch or update anything.",
		input:       gitRepoInput(false), read: readCheckoutStatus,
	}
	getTaskDiffAction = agentAction{
		name: "get_task_diff", area: areaGit,
		description: "Summarizes what a task changed as file paths and line counts. A shared checkout can include work by other tasks or people. Use ask_code for file contents.",
		input:       toolInput([]string{"task_id"}, map[string]any{"task_id": taskField, "offset": gitOffset()}),
		read:        readTaskDiff,
	}
)

func gitOffset() map[string]any {
	return map[string]any{"type": "integer", "minimum": 0, "description": "Use the preceding result's next_offset for the next page."}
}

func gitRepoInput(paged bool) map[string]any {
	fields := map[string]any{"project_id": projectField,
		"repo":      toolText("Optional repository path from list_branches."),
		"runner_id": toolText("Optional runner id from list_branches for a repository on a runner."),
	}
	if paged {
		fields["offset"] = gitOffset()
	}
	return toolInput([]string{"project_id"}, fields)
}

type gitRepoInputValues struct {
	ProjectID string `json:"project_id"`
	Repo      string `json:"repo"`
	RunnerID  string `json:"runner_id"`
	Offset    int    `json:"offset"`
}

func gitToolProject(ctx context.Context, o *Orchestrator, p *actionPerson, raw json.RawMessage) (gitRepoInputValues, Caller, error) {
	var in gitRepoInputValues
	if err := decodeAction(raw, &in); err != nil {
		return in, Caller{}, err
	}
	if in.Offset < 0 {
		return in, Caller{}, fmt.Errorf("%w: offset must be nonnegative", ErrInvalid)
	}
	project, err := p.project(ctx, o, in.ProjectID)
	if err != nil {
		return in, Caller{}, err
	}
	in.ProjectID, in.Repo, in.RunnerID = project.ID, strings.TrimSpace(in.Repo), strings.TrimSpace(in.RunnerID)
	return in, p.caller(project), nil
}

func (o *Orchestrator) authorizeGitRead(ctx context.Context, c Caller, projectID string) error {
	ok, err := o.callerReachesProject(ctx, c, projectID)
	if err == nil && !ok {
		return fmt.Errorf("%w: project %s", ErrNotFound, projectID)
	}
	return err
}

type gitToolPage[T any] struct {
	Items      []T  `json:"items"`
	NextOffset int  `json:"next_offset,omitempty"`
	Truncated  bool `json:"truncated,omitempty"`
}

func gitPage[T any](items []T, offset int, truncated bool) gitToolPage[T] {
	start := min(offset, len(items))
	end, size := start, 0
	for end < len(items) && end-start < maxToolList {
		raw, _ := json.Marshal(items[end])
		if size+len(raw) > 16<<10 && end > start {
			break
		}
		size += len(raw)
		end++
	}
	out := gitToolPage[T]{Items: slices.Clone(items[start:end]), Truncated: truncated}
	if out.Items == nil {
		out.Items = []T{}
	}
	if end < len(items) {
		out.NextOffset = end
	}
	return out
}

type gitReadProblem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func gitHostProblem(err error) *gitReadProblem {
	switch {
	case errors.Is(err, ErrOffline):
		return &gitReadProblem{"offline", "Delta Agent is offline."}
	case errors.Is(err, worktree.ErrNoRequestLookup), errors.Is(err, worktree.ErrNoRemote), errors.Is(err, worktree.ErrNotRepository), errors.Is(err, ErrForgeConnection):
		return &gitReadProblem{"no_connection", "The project repository has no usable Git host connection for this read."}
	case errors.Is(err, worktree.ErrRequestRate):
		return &gitReadProblem{"rate_limited", worktree.ErrRequestRate.Error()}
	case errors.Is(err, worktree.ErrRequestAccess):
		return &gitReadProblem{"access_denied", worktree.ErrRequestAccess.Error()}
	default:
		return &gitReadProblem{"host_unavailable", worktree.ErrRequestHost.Error()}
	}
}

type gitListRequest struct {
	taskRequest
	Source    string          `json:"source_branch,omitempty"`
	Tasks     []string        `json:"task_ids"`
	Problem   *gitReadProblem `json:"problem,omitempty"`
	CheckedAt *time.Time      `json:"checked_at,omitempty"`
	// Some forge APIs list a request without providing these details.
	DetailsUnavailable bool `json:"details_unavailable,omitempty"`
}

type gitRequestsAnswer struct {
	Repo     string                       `json:"repo,omitempty"`
	RunnerID string                       `json:"runner_id,omitempty"`
	Requests *gitToolPage[gitListRequest] `json:"requests,omitempty"`
	Problem  *gitReadProblem              `json:"problem,omitempty"`
}

func readMergeRequests(ctx context.Context, o *Orchestrator, p *actionPerson, raw json.RawMessage) (any, error) {
	in, c, err := gitToolProject(ctx, o, p, raw)
	if err != nil {
		return nil, err
	}
	out, err := o.projectRequestsAs(ctx, c, in)
	if err != nil {
		return nil, err
	}
	return o.maskGitResult(ctx, in.ProjectID, out)
}

func (o *Orchestrator) projectRequestsAs(ctx context.Context, c Caller, in gitRepoInputValues) (*gitRequestsAnswer, error) {
	if err := o.authorizeGitRead(ctx, c, in.ProjectID); err != nil {
		return nil, err
	}
	out := &gitRequestsAnswer{}
	if o.Offline() {
		out.Problem = gitHostProblem(ErrOffline)
		return out, nil
	}
	ref, scope, g, err := o.projectRepo(ctx, in.ProjectID, in.RunnerID, in.Repo)
	if errors.Is(err, worktree.ErrNotRepository) {
		out.Problem = gitHostProblem(err)
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	out.Repo, out.RunnerID = ref.Path, ref.RunnerID
	base, err := g.DefaultBranch(ctx, ref.Path)
	if err != nil && !errors.Is(err, worktree.ErrBranchMissing) {
		return nil, err
	}
	target, err := g.PullRequestTarget(ctx, ref.Path, base, base)
	if err != nil {
		return nil, err
	}
	d := target.RequestDestination
	if target.RemoteError != "" || d.TargetURL == "" {
		out.Problem = gitHostProblem(worktree.ErrNoRemote)
		return out, nil
	}
	provider := o.requestProvider(ctx, in.ProjectID, d, target.Detected)
	if provider == "" {
		out.Problem = gitHostProblem(worktree.ErrNoRequestLookup)
		return out, nil
	}
	dir := ref.Path
	if g.remote() {
		dir = ""
	}
	var forge *forgeAPI
	if provider.UsesAPI() {
		forge, err = o.forgeAPI(ctx, d, provider, in.ProjectID)
		if err != nil {
			out.Problem = gitHostProblem(err)
			return out, nil
		}
	}
	// The CLI path, runner sign-in and API credentials can differ by project.
	key := in.ProjectID + "\x00" + ref.key() + "\x00" + string(provider) + "\x00" + d.TargetURL
	if forge != nil {
		key += "\x00" + forge.connectionVersion
	}
	list, err := o.requestLists.get(ctx, key, func() (projectRequestList, error) {
		if forge != nil {
			return forge.listOpen(ctx)
		}
		urls, err := projectRequestURLsOn(ctx, g, d, provider, ref.Path, dir)
		return projectRequestList{urls: urls}, err
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		out.Problem = gitHostProblem(err)
		return out, nil
	}
	urls := list.urls
	truncated := len(urls) > worktree.ProjectRequestLimit
	page := gitPage(urls[:min(len(urls), worktree.ProjectRequestLimit)], in.Offset, truncated)
	shown := gitToolPage[gitListRequest]{Items: []gitListRequest{}, NextOffset: page.NextOffset, Truncated: page.Truncated}
	out.Requests = &shown
	if len(page.Items) == 0 {
		return out, nil
	}
	known := map[string]model.PullRequestEntry{}
	for _, u := range page.Items {
		known[u] = model.PullRequestEntry{URL: u, Repo: ref.Path, RunnerID: ref.RunnerID}
	}
	statuses := list.statuses
	if statuses == nil {
		found, err := o.prStatus.get(ctx, page.Items, o.requestStatusReads(known), false)
		if err != nil {
			return nil, err
		}
		statuses = make(map[string]*model.PullRequestStatus, len(found))
		for _, st := range found {
			if st != nil {
				statuses[st.URL] = st
			}
		}
	}

	recorded, err := o.projectPullRequests(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	byURL := map[string][]model.BranchTask{}
	for _, entry := range recorded {
		key := requestLinkKey(entry.URL)
		byURL[key] = append(byURL[key], entry.Tasks...)
	}
	repos, _ := d.Repos(provider)
	for _, u := range page.Items {
		item := gitListRequest{taskRequest: taskRequest{URL: u}, Tasks: []string{}, DetailsUnavailable: forge != nil}
		st := statuses[u]
		switch {
		case st == nil:
			item.Problem = gitHostProblem(worktree.ErrRequestHost)
		case st.Error != "":
			err := worktree.ProjectRequestError(st.Error)
			switch st.ErrorCode {
			case "gh_missing", "glab_missing", "az_missing":
				err = worktree.ErrNoRequestLookup
			case "gh_unauthenticated", "glab_unauthenticated", "az_unauthenticated":
				err = worktree.ErrRequestAccess
			}
			item.Problem = gitHostProblem(err)
		default:
			item.taskRequest = taskRequestOf(st, u)
			item.Source = st.SourceBranch
			item.CheckedAt = &st.CheckedAt
		}
		item.Unread = item.Problem != nil
		item.Tasks = taskIDs(byURL[requestLinkKey(u)])
		if len(item.Tasks) == 0 && st != nil && repos.Source != "" && strings.EqualFold(st.SourceRepo, repos.Source) && st.SourceBranch != "" {
			owners := branchOwners(scope.runs, scope.dirs, ref.key(), st.SourceBranch)
			for _, owner := range owners[:min(len(owners), 4)] {
				item.Tasks = append(item.Tasks, owner.TaskID)
			}
		}
		shown.Items = append(shown.Items, item)
	}
	return out, nil
}

// requestLinkKey ignores historical HTTP/HTTPS differences for provider URLs.
func requestLinkKey(raw string) string {
	for _, prefix := range []string{"https://", "http://"} {
		if key, ok := strings.CutPrefix(raw, prefix); ok {
			return strings.TrimSuffix(key, "/")
		}
	}
	return raw
}

func taskIDs(tasks []model.BranchTask) []string {
	out := []string{}
	for _, task := range tasks {
		if !slices.Contains(out, task.ID) {
			out = append(out, task.ID)
		}
		if len(out) == 4 {
			break
		}
	}
	return out
}

func projectRequestURLsOn(ctx context.Context, g *taskGit, d worktree.RequestDestination, p worktree.Provider, repo, localDir string) ([]string, error) {
	if g.remote() && g.rc.hello.Has(runnerapi.FeatureProjectGitRead) {
		var reply runnerapi.ProjectRequestsResponse
		err := g.call(ctx, runnerapi.PathProjectRequests, runnerapi.ProjectRequestsRequest{Dir: repo, Destination: d, Provider: p}, &reply)
		if err == nil || !errors.Is(err, worktree.ErrNoRequestLookup) {
			return reply.URLs, err
		}
	}
	return worktree.ProjectRequestURLs(ctx, d, p, localDir)
}

type gitListedRepo struct {
	Repo        string `json:"repo"`
	RunnerID    string `json:"runner_id,omitempty"`
	DefaultBase string `json:"default_base,omitempty"`
	Error       string `json:"error,omitempty"`
}

type gitListedBranch struct {
	Repo         string                `json:"repo"`
	RunnerID     string                `json:"runner_id,omitempty"`
	Name         string                `json:"name"`
	Ahead        int                   `json:"ahead"`
	Behind       int                   `json:"behind"`
	Merged       bool                  `json:"merged"`
	MergedBy     string                `json:"merged_by,omitempty"`
	PushState    string                `json:"push_state,omitempty"`
	PushRef      string                `json:"push_ref,omitempty"`
	RequestURL   string                `json:"request_url,omitempty"`
	Tasks        []string              `json:"task_ids"`
	Checkout     *model.BranchCheckout `json:"worktree,omitempty"`
	Cleanable    bool                  `json:"cleanable"`
	CleanupBlock string                `json:"cleanup_block,omitempty"`
}

func readGitBranches(ctx context.Context, o *Orchestrator, p *actionPerson, raw json.RawMessage) (any, error) {
	in, c, err := gitToolProject(ctx, o, p, raw)
	if err != nil {
		return nil, err
	}
	return o.projectBranchesAs(ctx, c, in)
}

func (o *Orchestrator) projectBranchesAs(ctx context.Context, c Caller, in gitRepoInputValues) (any, error) {
	if err := o.authorizeGitRead(ctx, c, in.ProjectID); err != nil {
		return nil, err
	}
	project, scope, err := o.projectRepos(ctx, in.ProjectID)
	if err != nil {
		return nil, err
	}
	if in.Repo != "" || in.RunnerID != "" {
		scope.repos = slices.DeleteFunc(scope.repos, func(ref branchRepo) bool {
			return ref.RunnerID != in.RunnerID || (in.Repo != "" && ref.Path != in.Repo)
		})
		if len(scope.repos) == 0 {
			return nil, fmt.Errorf("%w: repository is outside this project", ErrNotFound)
		}
	}
	report := o.branchReport(ctx, in.ProjectID, "", scope)
	out := struct {
		Repos []gitListedRepo `json:"repositories"`
		gitToolPage[gitListedBranch]
	}{Repos: []gitListedRepo{}}
	machines := map[string]bool{}
	truncated := false
	var rows []gitListedBranch
	type listed struct {
		rb *model.RepoBranches
		b  *model.GitBranch
	}
	var from []listed
	for r := range report.Repos {
		rb := &report.Repos[r]
		out.Repos = append(out.Repos, gitListedRepo{Repo: rb.Path, RunnerID: rb.RunnerID, DefaultBase: rb.DefaultBase, Error: rb.Error})
		machines[rb.RunnerID] = true
		truncated = truncated || rb.Truncated
		for i := range rb.Branches {
			b := &rb.Branches[i]
			from = append(from, listed{rb, b})
			rows = append(rows, gitListedBranch{Repo: rb.Path, RunnerID: rb.RunnerID, Name: b.Name,
				Ahead: b.Ahead, Behind: b.Behind, Merged: b.Merged, MergedBy: b.MergedBy,
				PushState: b.PushState, PushRef: b.PushRef, RequestURL: worktree.RedactURL(b.PRURL), Tasks: taskIDs(b.Tasks), Checkout: b.Checkout,
			})
		}
	}
	out.gitToolPage = gitPage(rows, in.Offset, truncated)
	live, err := o.liveBranchRuns(ctx, scope, machines)
	if err != nil {
		return nil, err
	}
	for i := range out.Items {
		row, at := &out.Items[i], from[in.Offset+i]
		if row.CleanupBlock, err = o.agentCleanupBlock(ctx, project, scope, live, at.rb, at.b); err != nil {
			return nil, err
		}
		row.Cleanable = row.CleanupBlock == ""
	}
	return o.maskGitResult(ctx, in.ProjectID, out)
}

func (o *Orchestrator) maskGitResult(ctx context.Context, projectID string, out any) (json.RawMessage, error) {
	mask, err := o.maskerForWrite(ctx, projectID)
	if err != nil {
		return nil, err
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(mask.MaskJSON(string(raw))), nil
}

func readCheckoutStatus(ctx context.Context, o *Orchestrator, p *actionPerson, raw json.RawMessage) (any, error) {
	in, c, err := gitToolProject(ctx, o, p, raw)
	if err != nil {
		return nil, err
	}
	out, err := o.checkoutStatusAs(ctx, c, in)
	if err != nil {
		return nil, err
	}
	return o.maskGitResult(ctx, in.ProjectID, out)
}

func (o *Orchestrator) checkoutStatusAs(ctx context.Context, c Caller, in gitRepoInputValues) (any, error) {
	if err := o.authorizeGitRead(ctx, c, in.ProjectID); err != nil {
		return nil, err
	}
	ref, _, g, err := o.projectRepo(ctx, in.ProjectID, in.RunnerID, in.Repo)
	if errors.Is(err, worktree.ErrNotRepository) {
		return map[string]bool{"git": false}, nil
	}
	if err != nil {
		return nil, err
	}
	st, err := g.Status(ctx, ref.Path)
	if err != nil {
		return nil, err
	}
	out := struct {
		Git            bool                     `json:"git"`
		Repo           string                   `json:"repo"`
		RunnerID       string                   `json:"runner_id,omitempty"`
		Branch         string                   `json:"branch,omitempty"`
		Detached       bool                     `json:"detached,omitempty"`
		DefaultBase    string                   `json:"default_base,omitempty"`
		Clean          *bool                    `json:"clean,omitempty"`
		Upstream       string                   `json:"upstream,omitempty"`
		Ahead          *int                     `json:"ahead,omitempty"`
		Behind         *int                     `json:"behind,omitempty"`
		FetchedAt      *time.Time               `json:"fetched_at,omitempty"`
		Live           *worktree.UpstreamStatus `json:"live_upstream,omitempty"`
		Problem        *gitReadProblem          `json:"live_problem,omitempty"`
		DefaultLive    *worktree.UpstreamStatus `json:"default_live_upstream,omitempty"`
		DefaultProblem *gitReadProblem          `json:"default_live_problem,omitempty"`
		Busy           []string                 `json:"busy_task_ids"`
		BusyCheckout   bool                     `json:"busy"`
	}{Git: st.Git, Repo: ref.Path, RunnerID: ref.RunnerID, Branch: st.Branch, Detached: st.Detached,
		Upstream: st.Upstream, FetchedAt: st.FetchedAt, Busy: []string{}}
	if !st.Git {
		return out, nil
	}
	out.DefaultBase, _ = g.DefaultBranch(ctx, ref.Path)
	dirty := slices.ContainsFunc(st.Entries, func(p model.GitPathStatus) bool { return p.Status != model.GitIgnored })
	if dirty || !st.Truncated {
		clean := !dirty
		out.Clean = &clean
	}
	if st.UpstreamKnown {
		out.Ahead, out.Behind = &st.Ahead, &st.Behind
	}
	busy, err := o.checkoutUsers(ctx, ref.RunnerID, ref.Path)
	if err != nil {
		return nil, err
	}
	out.BusyCheckout = len(busy) != 0
	// Other projects can block switching this checkout. Only this project's
	// own task ids are visible here.
	for _, b := range busy {
		t, err := o.st.GetTask(ctx, b.ID)
		if err != nil {
			return nil, err
		}
		if t != nil && t.ProjectID == in.ProjectID {
			out.Busy = append(out.Busy, b.ID)
		}
	}
	out.Live, out.Problem = o.liveUpstream(ctx, g, ref.Path, st.Branch)
	if out.DefaultBase != "" && out.DefaultBase != st.Branch {
		out.DefaultLive, out.DefaultProblem = o.liveUpstream(ctx, g, ref.Path, out.DefaultBase)
	}
	return out, nil
}

func (o *Orchestrator) liveUpstream(ctx context.Context, g *taskGit, path, branch string) (*worktree.UpstreamStatus, *gitReadProblem) {
	if o.Offline() {
		return nil, gitHostProblem(ErrOffline)
	}
	var state worktree.UpstreamStatus
	var result *worktree.UpstreamStatus
	var err error
	switch {
	case !g.remote():
		result, err = worktree.ReadUpstreamStatus(ctx, path, branch)
	case g.rc.hello.Has(runnerapi.FeatureProjectGitRead):
		err = g.call(ctx, runnerapi.PathGitUpstreamStatus, runnerapi.BranchRequest{Repo: path, Branch: branch}, &state)
		result = &state
	default:
		return nil, &gitReadProblem{"runner_update_required", "Update the runner to read live upstream state."}
	}
	if err != nil {
		if strings.Contains(err.Error(), "refused access") {
			err = worktree.ErrRequestAccess
		}
		return nil, gitHostProblem(err)
	}
	return result, nil
}

func readTaskDiff(ctx context.Context, o *Orchestrator, p *actionPerson, raw json.RawMessage) (any, error) {
	var in struct {
		TaskID string `json:"task_id"`
		Offset int    `json:"offset"`
	}
	if err := decodeAction(raw, &in); err != nil {
		return nil, err
	}
	if in.Offset < 0 {
		return nil, fmt.Errorf("%w: offset must be nonnegative", ErrInvalid)
	}
	task, project, err := p.task(ctx, o, in.TaskID)
	if err != nil {
		return nil, err
	}
	if err := o.authorizeGitRead(ctx, p.caller(project), task.ProjectID); err != nil {
		return nil, err
	}
	diff, err := o.taskDiffFor(ctx, task, true)
	if err != nil {
		return nil, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	if err != nil {
		return nil, err
	}
	page := gitPage(diff.Files, in.Offset, diff.Truncated)
	for i := range page.Items {
		page.Items[i].Path = mask.Mask(page.Items[i].Path)
	}
	return struct {
		TaskID string                      `json:"task_id"`
		Mode   string                      `json:"mode"`
		Files  gitToolPage[model.DiffFile] `json:"files"`
	}{task.ID, diff.Mode, page}, nil
}
