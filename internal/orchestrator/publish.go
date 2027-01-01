package orchestrator

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/worktree"
)

// Publishing a task's branch by the server: pushing it to the Git host and
// opening its request, when no person clicks through the dialog for it.
//
// publishFacts says what would go out and everything that is in the way, and
// publishBranch sends exactly that. Neither knows about Agent mode: who may
// publish, and on whose word, is up to the caller (thread_push_action.go for an
// agent). Anything else that publishes by itself, such as a rule of a project,
// belongs on these two, so that the same limits hold for it.
//
// The request itself goes the way of the dialog (openProjectRequest). It is
// never a forced push, never one to the branch the request goes into, to the
// host's default branch or to a protected one, and it never merges.

const (
	// publishReadTimeout bounds publishFacts.
	publishReadTimeout = 2 * time.Minute
	// maxPublishProblem bounds what a Git host said, in characters.
	maxPublishProblem = 300
)

// publishCase is the branch of a task as it could go out now.
type publishCase struct {
	task model.Task
	// ref is nil when the task has no branch.
	ref *taskBranchRef
	// state is nil while the Git host was not read.
	state    *worktree.PushState
	provider worktree.Provider
	// open is the request that is open for the branch already.
	open *worktree.OpenRequest
	// holds is each reason not to push, in words for a person.
	holds []string
}

func (c *publishCase) hold(words string) {
	if !slices.Contains(c.holds, words) {
		c.holds = append(c.holds, words)
	}
}

// target is the branch the request goes into.
func (c *publishCase) target() string {
	switch {
	case c.open != nil && c.open.Base != "":
		return c.open.Base
	case c.state != nil:
		return c.state.Base
	case c.ref != nil && c.ref.Base != "HEAD":
		return c.ref.Base
	}
	return ""
}

// nothing: the host has every commit, and the open request is on record.
func (c *publishCase) nothing() bool {
	return c.state != nil && c.state.Pushed && c.state.Unpushed == 0 && !c.state.Diverged &&
		c.open != nil && c.ref.Run.PRURL == c.open.URL
}

// blocks is why it cannot be pushed as a draft or, without draft, as a request
// that is ready.
func (c *publishCase) blocks(draft bool) []string {
	out := slices.Clone(c.holds)
	if !draft && c.open == nil && c.state != nil && c.state.Conflicts {
		out = append(out, "it conflicts with "+c.state.Base+", so its request can only be a draft until that is solved")
	}
	return out
}

func (c *publishCase) refusal(draft bool) error {
	if blocks := c.blocks(draft); len(blocks) > 0 {
		return conflict("it was not pushed: %s", strings.Join(blocks, "; "))
	}
	return nil
}

// publishFacts reads what a push of the task's branch would do and what is in
// its way. What cannot be read is in the way. It changes nothing here or on the
// host. full is for a push that is about to be offered or made: it stops at a
// task that is still busy, brings in the target branch to compare with and asks
// the host for the open request. Without it the request on record counts.
func (o *Orchestrator) publishFacts(ctx context.Context, task model.Task, full bool) *publishCase {
	ctx, cancel := context.WithTimeout(ctx, publishReadTimeout)
	defer cancel()
	c := &publishCase{task: task}
	_, ref, err := o.settledBranch(ctx, task.ID)
	if err != nil {
		if errors.Is(err, ErrNoBranch) {
			c.hold("it has no branch of its own")
		} else {
			o.publishUnread(c, "branch", err)
		}
		return c
	}
	c.ref = ref
	o.publishRecords(ctx, c)
	if full && len(c.holds) > 0 {
		return c
	}
	g, err := o.pushGit(task)
	if err != nil {
		o.publishUnread(c, "machine", err)
		return c
	}
	o.publishTree(ctx, c, g)
	if full && len(c.holds) > 0 {
		return c
	}
	o.publishHost(ctx, c, g, full)
	return c
}

// publishRecords judges by what Delta Agent has on record: whether anyone still
// works on the branch, and whether it may be pushed at all.
func (o *Orchestrator) publishRecords(ctx context.Context, c *publishCase) {
	if words := o.publishBusy(c.task, c.ref.Run); words != "" {
		c.hold(words)
	}
	asked, err := o.st.ListTaskSecretRequests(ctx, c.task.ID)
	if err != nil {
		o.publishUnread(c, "secret requests", err)
	}
	if slices.ContainsFunc(asked, func(r model.SecretRequest) bool { return r.Status == model.SecretRequestPending }) {
		c.hold("a request for a secret waits for the person")
	}
	if waits, err := o.questionWaits(ctx, c.task.ID); err != nil {
		o.publishUnread(c, "sandbox questions", err)
	} else if waits {
		c.hold("a question of its sandbox waits for the person")
	}
	runs, err := o.st.ListBranchRuns(ctx, c.task.ProjectID)
	if err != nil {
		o.publishUnread(c, "branches", err)
	}
	// A repository can be on record by the path of a worktree, so the name of
	// the branch and the machine decide.
	if slices.ContainsFunc(runs, func(r store.BranchRun) bool {
		return r.TaskID != c.task.ID && r.Run.RunnerID == c.ref.Run.RunnerID && (r.TaskStatus.Active() || r.TaskStatus == model.TaskQueued) &&
			nonEmpty(r.Run.Branch, r.Run.CheckoutBranch) == c.ref.Branch
	}) {
		c.hold("another task is working on the same branch")
	}
	project, err := o.getProject(ctx, c.task.ProjectID)
	switch {
	case err != nil:
		o.publishUnread(c, "project", err)
	case model.BranchProtected(project.ProtectedBranches, c.ref.Branch):
		c.hold(c.ref.Branch + " is a protected branch of the project")
	}
	if c.ref.Branch == c.ref.Base {
		c.hold("it worked on " + c.ref.Branch + " itself, the branch a request would go into")
	}
}

// publishBusy says what a task is still busy with or waits for, "" for nothing.
func (o *Orchestrator) publishBusy(task model.Task, run model.Run) string {
	switch task.Status {
	case model.TaskQueued:
		return "it has not started yet"
	case model.TaskStarting, model.TaskRunning:
		return "it is still working"
	case model.TaskWaiting:
		return "it has background work or a subtask that is not finished"
	case model.TaskDone, model.TaskFailed, model.TaskStopped:
		return ""
	}
	switch o.taskWaitsFor(task.ID).kind {
	case waitsPermission:
		return "it has an open permission request"
	case waitsQuestion:
		return "it has an open question"
	case waitsSpend:
		return "it is paused at its spend limit"
	}
	if o.dialogOpen(task.ID) {
		return "it has an open permission request, or another dialog that only the person answers"
	}
	if task.Status == model.TaskNeedsInput {
		return "it waits for an answer from the person"
	}
	if _, _, ok := o.settledTurn(task.ID); ok {
		return ""
	}
	if !o.runGoesOn(task.ID) {
		if run.Status != model.RunRunning {
			return "" // no agent is left that could still do anything
		}
		return "Delta Agent does not know yet whether its last turn is over"
	}
	return "its last turn is not over: a message, background work or a question is still open"
}

func (o *Orchestrator) dialogOpen(taskID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar := o.active[taskID]
	return ar != nil && ar.dialog != nil
}

// runGoesOn reports whether a run of the task is starting or going on.
func (o *Orchestrator) runGoesOn(taskID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, starting := o.starting[taskID]
	return starting || o.active[taskID] != nil
}

// publishTree wants every change in the task's folder committed on its branch.
// A folder that is gone holds nothing back: what goes out are the commits.
func (o *Orchestrator) publishTree(ctx context.Context, c *publishCase, g *taskGit) {
	checkouts, err := g.Checkouts(ctx, c.task.RepoPath)
	if err != nil {
		o.publishUnread(c, "checkouts", err)
		return
	}
	dir, own := "", c.ref.Run.WorktreePath
	for _, at := range checkouts {
		if at.Branch == c.ref.Branch && !at.Missing {
			dir = at.Path
		}
	}
	if dir == "" && c.ref.Isolated && own != "" {
		if _, err := g.ReadExact(ctx, own, c.ref.Branch, c.ref.Branch); err == nil {
			c.hold("its folder is not on " + c.ref.Branch + " any more")
		}
		return
	}
	if dir == "" {
		return
	}
	s, err := g.ReadExact(ctx, dir, c.ref.Branch, c.ref.Branch)
	switch {
	case err != nil:
		o.publishUnread(c, "folder", err)
	case !s.Clean:
		c.hold("its folder has changes that are not committed")
	}
}

// publishHost compares the branch with the Git host and finds its request.
func (o *Orchestrator) publishHost(ctx context.Context, c *publishCase, g *taskGit, full bool) {
	query := worktree.PushQuery{Repo: c.task.RepoPath, Branch: c.ref.Branch, Base: c.ref.Base, Full: full}
	s, err := g.ReadPush(ctx, query)
	if err != nil {
		o.publishUnread(c, "host", err)
		return
	}
	c.state = s
	if c.provider = o.requestProvider(ctx, c.task.ProjectID, s.Destination, s.Provider); c.provider == "" {
		c.hold("Delta Agent does not know what kind of Git host this repository is on, so it cannot open a request there")
	}
	c.open = s.Request
	if full && c.provider.UsesAPI() {
		forge, err := o.forgeAPI(ctx, s.Destination, c.provider, c.task.ProjectID)
		if err == nil {
			_, err = forge.prepare(ctx, s.Base)
		}
		if err == nil {
			c.open, err = forge.openOf(ctx, c.ref.Branch)
		}
		if err != nil {
			o.publishUnread(c, "request", err)
		}
	}
	if c.open == nil {
		o.publishRecorded(ctx, c, full)
	}
	if base := c.target(); base != s.Base {
		// An open request can go into another branch than the task came from.
		query.Base, query.Full = base, false
		if s, err = g.ReadPush(ctx, query); err != nil {
			o.publishUnread(c, "host", err)
			return
		}
		c.state = s
	}
	main := c.ref.Branch == s.Default || s.Default == "" && (c.ref.Branch == "main" || c.ref.Branch == "master")
	switch {
	case c.ref.Branch == s.Base:
		c.hold("it worked on " + s.Base + " itself, the branch a request would go into")
	case main:
		c.hold(c.ref.Branch + " is the main branch on the Git host")
	case s.BaseMissing:
		c.hold("the Git host has no branch " + s.Base + ", which its request would go into")
	case s.Diverged:
		c.hold("the branch on the Git host has commits that are not here, and Delta Agent never overwrites those")
	case s.Own == 0:
		c.hold("it has no commits that are not in " + s.Base + " already")
	}
}

// publishRecorded judges the request on record while none is known to be open.
func (o *Orchestrator) publishRecorded(ctx context.Context, c *publishCase, full bool) {
	st := o.recordedRequest(ctx, c.task, c.ref, full)
	switch {
	case st == nil || st.SourceBranch != "" && st.SourceBranch != c.ref.Branch:
	case st.State == model.PullRequestOpen:
		if !full { // else the host just said that it is not
			c.open = &worktree.OpenRequest{URL: c.ref.Run.PRURL, Base: st.TargetBranch, Draft: st.Draft}
		}
	case st.State == model.PullRequestMerged && st.HeadCommit == c.state.Head:
		c.hold("its request is merged, and nothing was committed since")
	case st.State == model.PullRequestClosed:
		c.hold("its request was closed on the Git host without a merge; reopen that one, or remove the branch there")
	}
}

// publishUnread holds a push for something that could not be read.
func (o *Orchestrator) publishUnread(c *publishCase, what string, err error) {
	o.log.Info("a branch cannot be pushed", "task", c.task.ID, "unread", what, "err", publishProblem(err))
	c.hold(publishProblem(err))
}

// publishBranch pushes exactly the commit that c was read for and opens a
// request, or leaves it at the push when one is open for the branch already.
// The caller has checked c.refusal. more goes on the timeline event that
// records it.
//
// It is safe to repeat after a failure or a restart: a push of what is there
// already changes nothing, and an open request is found before a second one is
// made.
func (o *Orchestrator) publishBranch(ctx context.Context, c *publishCase, title, body string, draft bool, more map[string]any) (*worktree.PullRequest, error) {
	g, err := o.pushGit(c.task)
	if err != nil {
		return nil, o.publishFailure(ctx, c.task, err)
	}
	dest := c.state.Destination
	pr, err := g.openProjectRequest(ctx, c.task.ProjectID, worktree.PullRequestInput{
		Repo: c.task.RepoPath, Branch: c.ref.Branch, BaseBranch: c.state.Base, Title: title, Body: plainLines(body),
		Provider: c.provider, Expected: &dest, Draft: draft, Commit: c.state.Head, Single: true,
	})
	if err != nil {
		return nil, o.publishFailure(ctx, c.task, err)
	}
	event := map[string]any{"commit": c.state.Head, "commits": c.state.Unpushed}
	if c.state.Conflicts {
		event["conflicts"] = true
	}
	if pr.Existing && c.open != nil {
		draft = c.open.Draft
	}
	if draft {
		event["draft"] = true
	}
	for key, value := range more {
		event[key] = value
	}
	o.recordRequest(ctx, c.task.ID, c.ref.Run.ID, pr, event)
	return pr, nil
}

// commandLine is a line that GitLab, or a bot on another host, would run as a
// command when it stands in a description: /merge is one of them.
var commandLine = regexp.MustCompile(`(?m)^([ \t]*)/([A-Za-z])`)

// plainLines keeps a description text: it reads the same, and commands nothing.
func plainLines(body string) string {
	return commandLine.ReplaceAllString(strings.ReplaceAll(body, "\r", ""), `$1\/$2`)
}

// publishFailure is an error of a push or a request, logged and fit to show.
func (o *Orchestrator) publishFailure(ctx context.Context, task model.Task, err error) error {
	words := "the push did not succeed"
	if mask, maskErr := o.maskerForWrite(ctx, task.ProjectID); maskErr == nil {
		words = mask.Mask(publishProblem(err))
	}
	o.log.Warn("push a branch", "task", task.ID, "err", words)
	return conflict("%s", words)
}

// urlUser is the sign-in part of an address.
var urlUser = regexp.MustCompile(`(://)[^/\s@]*@`)

// publishProblem words an error of Git, a host or its CLI for a person. What
// those printed is left out, since it can hold a credential, except the reason
// a host gave for not opening a request.
func publishProblem(err error) string {
	detail := func(known error) string {
		_, after, _ := strings.Cut(err.Error(), known.Error()+": ")
		after = urlUser.ReplaceAllString(strings.Join(strings.Fields(after), " "), "$1")
		return truncate(after, maxPublishProblem)
	}
	because := func(words string, known error) string {
		if d := detail(known); d != "" {
			return words + ": " + d
		}
		return words
	}
	var old *RunnerUnsupportedError
	switch {
	case errors.As(err, &old):
		return old.Message
	case errors.Is(err, ErrOffline):
		return "Delta Agent is offline"
	case errors.Is(err, ErrSecretsLocked):
		return "the secrets key is locked, so Delta Agent cannot check the text for secrets"
	case errors.Is(err, ErrForgeConnection):
		return "this project has no working connection to its Git host; check it in the project's connections"
	case errors.Is(err, worktree.ErrSignInNoAnswer):
		return because("the Git sign-in did not answer in time", worktree.ErrSignInNoAnswer)
	case errors.Is(err, worktree.ErrRemoteUnread):
		return because("the Git host could not be read", worktree.ErrRemoteUnread)
	case errors.Is(err, worktree.ErrPushFailed):
		return because("the push did not succeed", worktree.ErrPushFailed)
	case errors.Is(err, worktree.ErrPRFailed):
		return because("the branch is pushed, but its request could not be opened", worktree.ErrPRFailed)
	case errors.Is(err, worktree.ErrRequestStatus):
		return "the Git host did not say which requests are open for the branch"
	case errors.Is(err, worktree.ErrNoRemote):
		return "the repository has no Git remote that Delta Agent can push to"
	case errors.Is(err, worktree.ErrProviderUnknown):
		return "the address of the repository's remote is not one Delta Agent can open a request at"
	case errors.Is(err, worktree.ErrGHMissing):
		return "gh, the command line of GitHub, is not installed on the machine of this task"
	case errors.Is(err, worktree.ErrGHAuth):
		return "gh, the command line of GitHub, is not signed in on the machine of this task"
	case errors.Is(err, worktree.ErrGLabMissing):
		return "glab, the command line of GitLab, is not installed on the machine of this task"
	case errors.Is(err, worktree.ErrGLabAuth):
		return "glab, the command line of GitLab, is not signed in on the machine of this task"
	case errors.Is(err, worktree.ErrAzMissing):
		return "az, the command line of Azure, or its azure-devops extension is not installed on the machine of this task"
	case errors.Is(err, worktree.ErrAzAuth):
		return "az, the command line of Azure, is not signed in on the machine of this task"
	case errors.Is(err, worktree.ErrMoved):
		return "the branch got other commits at the same moment"
	case errors.Is(err, worktree.ErrBranchMissing):
		return "its branch is no longer in the repository"
	case errors.Is(err, worktree.ErrNotRepository):
		return "it worked in a folder without Git"
	case errors.Is(err, context.DeadlineExceeded):
		return "the Git host, or the Git sign-in on the machine of this task, took too long to answer"
	case errors.Is(err, ErrUnavailable):
		return "the machine of this task cannot be reached now"
	case errors.Is(err, ErrConflict):
		return "the Git remote of the repository changed at the same moment"
	}
	return "Delta Agent could not read its folder, its branch or its Git host"
}
