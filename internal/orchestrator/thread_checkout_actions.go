package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/runnerapi"
	"deltaagent.app/delta-agent/internal/worktree"
)

// The main checkout of a project for an agent of Agent mode: fetch, pull,
// switch the branch and clean up what is merged. How a checkout is moved, and
// what keeps it from that, is checkout_update.go's; what may be cleaned up is
// branch_cleanup_merged.go's. Here is who may, and what the person sees.
//
//   - fetch_project moves nothing the person works with, only what Git knows of
//     the remote, so it never asks.
//   - pull_branch asks on a card on every level, unless the owner of the agent
//     switched that off for it (ThreadAgent.PullBranches). No tool of an agent
//     reaches the switch. A conversation with a page or a file in it asks all
//     the same.
//   - switch_branch and clean_up_branches always ask, on every level and with
//     every setting (approvalFor).
//   - A card shows exactly what will change, as read when it was made. When it
//     is something else by the time the person accepts, it asks again with the
//     new facts.

const (
	fetchProjectName    = "fetch_project"
	pullBranchName      = "pull_branch"
	switchBranchName    = "switch_branch"
	cleanUpBranchesName = "clean_up_branches"

	// maxCleanupShown is how many branches and worktrees one card lists.
	maxCleanupShown = 25
)

// pullInstructions and proposePullInstructions extend actionInstructions for an
// agent that may pull by itself, and for one that may not.
const (
	pullInstructions = ` When the person asks you to bring the local copy of a project up to date, for example after a merge, do it with pull_branch, in the git area. They let you do that without asking them, so do not ask first whether you may. It can still become a card that they accept, and then say that it waits.` + checkoutRules

	proposePullInstructions = ` When the person asks you to bring the local copy of a project up to date, for example after a merge, propose it with pull_branch, in the git area, which gives them a card to accept. They can let you pull by yourself, in your settings; you cannot change that.` + checkoutRules

	checkoutRules = ` Never start a task to pull, fetch, switch a branch or clean up branches: Delta Agent does that itself, with pull_branch, fetch_project, switch_branch and clean_up_branches. Switching and cleaning up always give the person a card. Do them only when the person asked for it, in this conversation or in your standing instructions. When Delta Agent refuses, tell the person the reason it names, and never ask the agent of a task to get around it. Work that was merged on the Git host counts as merged here only once the local branch has it, so pull before you clean up after a merge. A pull rebuilds and restarts nothing: say so when the person may expect a running program to change.`
)

func checkoutInput(required []string, more map[string]any) map[string]any {
	fields := gitRepoInput(false)["properties"].(map[string]any)
	for name, field := range more {
		fields[name] = field
	}
	return toolInput(append([]string{"project_id"}, required...), fields)
}

var (
	fetchProjectAction = agentAction{
		name: fetchProjectName, area: areaGit,
		description: "Fetches from the Git host into a project's repository and answers with the status of its main checkout afterwards. It changes no file and no local branch, so it needs no approval. pull_branch fetches by itself.",
		input:       gitRepoInput(false), read: fetchProject, moves: true,
	}
	pullBranchAction = agentAction{
		name: pullBranchName, area: areaGit,
		description: "Fetches, and brings the branch that is checked out in a project's main checkout up to date with the Git host, by a fast-forward only. Use it after a merge instead of a task. " +
			"Delta Agent refuses while the checkout has uncommitted changes, while a task works in it and when the branch has diverged or has commits that are not on the Git host, and says which it is. It never switches the branch, and it rebuilds and restarts nothing. " +
			"When the person lets you pull it can happen at once. Else it becomes a card that shows the branch and its old and new commit.",
		input: checkoutInput(nil, map[string]any{"branch": toolText("The branch that has to be the one checked out, such as main: refuse when it is another. Without it: whichever is checked out.")}),
		plan:  planPullBranch, made: madeCheckoutMove, repeats: true, reads: true, retries: true,
	}
	switchBranchAction = agentAction{
		name: switchBranchName, area: areaGit,
		description: "Switches a project's main checkout to another local branch. The person always gets a card with both branches and their commits. " +
			"Delta Agent refuses while the checkout has uncommitted changes, while a task works in it and when another worktree has the branch checked out. It makes no branch and pulls nothing.",
		input: checkoutInput([]string{"branch"}, map[string]any{"branch": toolText("The local branch to check out, from list_branches.")}),
		plan:  planSwitchBranch, made: madeCheckoutMove, repeats: true, reads: true, retries: true,
	}
	cleanUpBranchesAction = agentAction{
		name: cleanUpBranchesName, area: areaGit,
		description: fmt.Sprintf("Removes merged local branches of one repository, with the worktrees Delta Agent made for them. The person always gets a card that lists each branch, its commit and its worktree, at most %d. ", maxCleanupShown) +
			"Without branches and worktrees it takes everything that tasks left behind and that can go; name one to take that one, also when no task made it. " +
			"Delta Agent refuses one with work that the local default branch does not have, with uncommitted changes, or whose task is not finished, and says which it is. It never deletes anything on the Git host.",
		input: checkoutInput(nil, map[string]any{
			"branches":  map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Only these local branches, by name from list_branches."},
			"worktrees": map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Only these worktrees that are on no branch, by path from list_branches."},
		}),
		plan: planCleanUpBranches, made: madeCleanup, repeats: true, reads: true, retries: true,
	}
)

// isCheckoutAction: its texts are about a project's repository and go with it.
func isCheckoutAction(name string) bool {
	return name == pullBranchName || name == switchBranchName || name == cleanUpBranchesName
}

// errMayNotPull is no failure: the call waits for the person after all
// (settleAction).
var errMayNotPull = conflict("the person does not let you pull this by yourself")

// changeRepo is the project of a call that may change its checkout.
func (p *actionPerson) changeRepo(ctx context.Context, o *Orchestrator, id string) (*model.Project, *secretMasker, error) {
	if p.paused {
		return nil, nil, ErrAgentPaused
	}
	project, err := p.changeProject(ctx, o, id)
	if err != nil {
		return nil, nil, err
	}
	mask, err := o.maskerForWrite(ctx, project.ID)
	return project, mask, err
}

// --- fetching ------------------------------------------------------------------

func fetchProject(ctx context.Context, o *Orchestrator, p *actionPerson, raw json.RawMessage) (any, error) {
	in, c, err := gitToolProject(ctx, o, p, raw)
	if err != nil {
		return nil, err
	}
	if _, _, err := p.changeRepo(ctx, o, in.ProjectID); err != nil {
		return nil, err
	}
	ref, _, g, err := o.projectRepo(ctx, in.ProjectID, in.RunnerID, in.Repo)
	if errors.Is(err, worktree.ErrNotRepository) {
		return nil, conflict("the folder of this project is not a Git checkout")
	}
	if err != nil {
		return nil, err
	}
	up, err := g.BranchUpstream(ctx, ref.Path, true)
	if err == nil {
		err = o.fetchUpstream(ctx, g, up)
	}
	if err != nil {
		return nil, conflict("nothing was fetched in %s: %s", ref.Path, o.checkoutProblem(ref, "remote", err))
	}
	in.Repo, in.RunnerID = ref.Path, ref.RunnerID
	out, err := o.checkoutStatusAs(ctx, c, in)
	if err != nil {
		return nil, err
	}
	return o.maskGitResult(ctx, in.ProjectID, out)
}

// --- pulling and switching -------------------------------------------------------

// moveInput is a pull or a switch as it is asked for, and as it is stored:
// Shown is the server's and never taken from a call.
type moveInput struct {
	ProjectID string     `json:"project_id"`
	Repo      string     `json:"repo,omitempty"`
	RunnerID  string     `json:"runner_id,omitempty"`
	Branch    string     `json:"branch,omitempty"`
	Shown     *moveShown `json:"shown,omitempty"`
}

// moveShown is what a pull or a switch changes, as the card says it.
type moveShown struct {
	shownRepo
	// Branch is the one checked out, empty for a detached HEAD, and Into the
	// one to switch to.
	Branch string `json:"branch,omitempty"`
	Into   string `json:"into,omitempty"`
	From   string `json:"from"`
	To     string `json:"to"`
	// Upstream is what a pull follows. Count counts the commits it brings and
	// Commits names the newest of those, masked.
	Upstream string                `json:"upstream,omitempty"`
	Count    int                   `json:"count,omitempty"`
	Commits  []worktree.PushCommit `json:"commits,omitempty"`
	// Default is the default branch when a pull is of another one, which
	// leaves that as it is.
	Default string `json:"default_branch,omitempty"`
}

// shownRepo is the repository a card is about.
type shownRepo struct {
	Repo     string `json:"repo"`
	RunnerID string `json:"runner_id,omitempty"`
	Runner   string `json:"runner,omitempty"`
}

func (o *Orchestrator) shownRepoOf(ctx context.Context, ref branchRepo, mask *secretMasker) shownRepo {
	return shownRepo{Repo: mask.Mask(ref.Path), RunnerID: ref.RunnerID, Runner: mask.Mask(o.runnerName(ctx, ref.RunnerID))}
}

func (r shownRepo) same(now shownRepo) bool { return r.Repo == now.Repo && r.RunnerID == now.RunnerID }

func (o *Orchestrator) shownMove(ctx context.Context, c *checkoutCase, mask *secretMasker) *moveShown {
	p := c.point
	s := &moveShown{shownRepo: o.shownRepoOf(ctx, c.ref, mask), Branch: mask.Mask(p.Branch), Into: mask.Mask(c.into), From: p.Head, To: c.move().To}
	if c.into != "" {
		return s
	}
	s.Upstream, s.Count = mask.Mask(p.Upstream), p.Behind
	for _, commit := range p.Commits {
		s.Commits = append(s.Commits, worktree.PushCommit{Commit: commit.Commit, Subject: mask.Mask(commit.Subject)})
	}
	if c.base != "" && c.base != p.Branch {
		s.Default = mask.Mask(c.base)
	}
	return s
}

// same reports whether a person who saw s was shown the move that would be made
// now.
func (s *moveShown) same(now *moveShown) bool {
	return s != nil && s.shownRepo.same(now.shownRepo) && s.Branch == now.Branch && s.Into == now.Into &&
		s.Upstream == now.Upstream && s.From == now.From && s.To == now.To
}

func planPullBranch(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	return o.planMove(ctx, p, input, false)
}

func planSwitchBranch(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	return o.planMove(ctx, p, input, true)
}

func (o *Orchestrator) planMove(ctx context.Context, p *actionPerson, input json.RawMessage, switches bool) (actionPlan, error) {
	var plan actionPlan
	var in moveInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	project, mask, err := p.changeRepo(ctx, o, in.ProjectID)
	if err != nil {
		return plan, err
	}
	in.Branch = strings.TrimSpace(in.Branch)
	if switches && in.Branch == "" {
		return plan, fmt.Errorf("%w: branch is required", ErrInvalid)
	}
	read := o.pullFacts
	if switches {
		read = o.switchFacts
	}
	c, err := read(ctx, project.ID, strings.TrimSpace(in.RunnerID), strings.TrimSpace(in.Repo), in.Branch)
	if err != nil {
		return plan, err
	}
	in.ProjectID, in.Repo, in.RunnerID, in.Shown = project.ID, c.ref.Path, c.ref.RunnerID, nil
	if c.point != nil && c.refusal() == nil {
		in.Shown = o.shownMove(ctx, c, mask)
	}
	plan.project, plan.title, plan.input = project.ID, mask.Mask(filepath.Base(c.ref.Path)), in
	switch {
	case switches:
		plan.asks = model.ApprovalSwitching
	case p.pulls:
		plan.asks = allowedByOwner
	default:
		plan.asks = model.ApprovalPulling
	}
	// One card for a checkout, whatever its commits were when it was made.
	plan.same = sameOpen(func(was moveInput) bool {
		return was.ProjectID == in.ProjectID && was.Repo == in.Repo && was.RunnerID == in.RunnerID && (!switches || was.Branch == in.Branch)
	})
	if c.nothing() {
		plan.nothing = nothingToMove(in.Shown)
	}
	plan.check = func(context.Context) error { return c.refusal() }
	plan.run = func(ctx context.Context, id string) (string, error) {
		return project.ID, o.runMove(ctx, p, id, c, in)
	}
	return plan, nil
}

func nothingToMove(s *moveShown) string {
	if s.Into != "" {
		return fmt.Sprintf("%s is checked out in %s already.", s.Into, s.Repo)
	}
	return fmt.Sprintf("There is nothing to pull: %s in %s is up to date with %s, at %s.", s.Branch, s.Repo, s.Upstream, shortCommit(s.From)) + s.notDefault()
}

func (s *moveShown) notDefault() string {
	if s.Default == "" {
		return ""
	}
	return fmt.Sprintf(" The default branch, %s, is not the one checked out there and stays as it was.", s.Default)
}

// runMove pulls or switches for the agent of a thread, or refuses. c is what
// was read a moment ago.
func (o *Orchestrator) runMove(ctx context.Context, p *actionPerson, id string, c *checkoutCase, in moveInput) error {
	// Only the record says that a person accepted it, and what they saw.
	act, err := o.st.GetAgentAction(ctx, p.owner, p.thread, id)
	if err != nil {
		return err
	}
	if err := c.refusal(); err != nil {
		return err
	}
	accepted := act.Approval != ""
	if accepted {
		var was moveInput
		if err := json.Unmarshal(act.Input, &was); err != nil {
			return err
		}
		switch {
		case c.nothing() && was.Shown != nil && was.Shown.Into == in.Shown.Into && (c.into != "" || was.Shown.Branch == in.Shown.Branch):
			return nil // somebody was first
		case c.nothing():
			return conflict("another branch is checked out now. %s", nothingToMove(in.Shown))
		case !was.Shown.same(in.Shown):
			return &cardRenewed{input: in, reason: "the checkout or its branch has changed since you were asked: look at it again"}
		}
	}
	// Fetching takes a while: what a click can change meanwhile is read again,
	// the permission too.
	now, err := o.actionPerson(ctx, p.owner, p.thread)
	if err != nil {
		return err
	}
	if _, _, err := now.changeRepo(ctx, o, c.projectID); err != nil {
		return err
	}
	if !accepted && (c.into != "" || !now.pulls) {
		return errMayNotPull
	}
	return o.moveCheckout(ctx, c)
}

// madeCheckoutMove is the project when the checkout stands where the action
// was to bring it. A runner that is away cannot say, and trying again is safe.
func madeCheckoutMove(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	in, err := storedInput[moveInput](ctx, o, owner, thread, id)
	if err != nil || in.Shown == nil {
		return "", err
	}
	g, err := o.checkoutGit(in.RunnerID)
	if err != nil {
		return "", nil
	}
	p, err := g.ReadCheckoutPoint(ctx, in.Repo, "")
	if err != nil {
		return "", nil
	}
	if branch := firstNonEmpty(in.Shown.Into, in.Shown.Branch); p.Branch != branch || p.Head != in.Shown.To {
		return "", nil
	}
	return in.ProjectID, nil
}

// sameOpen matches an open action of the same name whose input is alike.
func sameOpen[T any](alike func(was T) bool) func(act model.AgentAction, thisTurn bool) bool {
	return func(act model.AgentAction, _ bool) bool {
		var was T
		return (act.State == model.ActionWaiting || act.State == model.ActionRunning) && json.Unmarshal(act.Input, &was) == nil && alike(was)
	}
}

// --- cleaning up -----------------------------------------------------------------

// cleanupInput is a clean-up as it is asked for, and as it is stored: Shown is
// the server's and never taken from a call.
type cleanupInput struct {
	ProjectID string        `json:"project_id"`
	Repo      string        `json:"repo,omitempty"`
	RunnerID  string        `json:"runner_id,omitempty"`
	Branches  []string      `json:"branches,omitempty"`
	Worktrees []string      `json:"worktrees,omitempty"`
	Shown     *cleanupShown `json:"shown,omitempty"`
}

// cleanupShown is what a clean-up removes, as the card says it.
type cleanupShown struct {
	shownRepo
	// Base is the branch that has the work of each of them.
	Base  string        `json:"base"`
	Items []cleanupItem `json:"items"`
	// More counts what could go too and did not fit.
	More int `json:"more,omitempty"`
	// Removed is what an earlier try of the same card removed.
	Removed []cleanupItem `json:"removed,omitempty"`
}

// cleanupItem is a branch with its worktree, or a worktree on no branch.
type cleanupItem struct {
	Branch   string `json:"branch,omitempty"`
	Commit   string `json:"commit"`
	Worktree string `json:"worktree,omitempty"`
	// Tasks are the titles of the tasks that worked on it, masked.
	Tasks []string `json:"tasks,omitempty"`
	// Left is why an earlier try left it alone.
	Left string `json:"left,omitempty"`
}

func (i cleanupItem) name() string { return firstNonEmpty(i.Branch, i.Worktree) }

// cleanupCase is the branches and worktrees of one repository as they stand.
type cleanupCase struct {
	project *model.Project
	ref     branchRepo
	scope   *branchScope
	report  *model.BranchReport
	rb      *model.RepoBranches
	live    map[string]string
}

func (o *Orchestrator) cleanupFacts(ctx context.Context, project *model.Project, runnerID, repo string) (*cleanupCase, error) {
	ref, scope, _, err := o.projectRepo(ctx, project.ID, runnerID, repo)
	if errors.Is(err, worktree.ErrNotRepository) {
		return nil, conflict("the folder of this project is not a Git checkout")
	}
	if err != nil {
		return nil, err
	}
	scope.repos = []branchRepo{ref}
	c := &cleanupCase{project: project, ref: ref, scope: scope}
	return c, o.readCleanup(ctx, c)
}

func (o *Orchestrator) readCleanup(ctx context.Context, c *cleanupCase) error {
	c.report = o.branchReport(ctx, c.project.ID, "", c.scope)
	if len(c.report.Repos) != 1 {
		return conflict("the branches of %s could not be read", c.ref.Path)
	}
	if c.rb = &c.report.Repos[0]; c.rb.Error != "" {
		return conflict("the branches of %s could not be read: %s", c.ref.Path, c.rb.Error)
	}
	var err error
	c.live, err = o.liveBranchRuns(ctx, c.scope, map[string]bool{c.ref.RunnerID: true})
	return err
}

// agentCleanupBlock is why an agent may not have a listed branch or worktree
// removed, "" when it may: mergedCleanupBlock, and what a person at the Work
// screen would judge by eye. It names no task of another project.
func (o *Orchestrator) agentCleanupBlock(ctx context.Context, project *model.Project, scope *branchScope, live map[string]string, rb *model.RepoBranches, b *model.GitBranch) (string, error) {
	c := b.Checkout
	why := mergedCleanupBlock(b, rb.Base, "")
	switch {
	case why != "":
		return why, nil
	case b.Name != "" && model.BranchProtected(project.ProtectedBranches, b.Name):
		return "it is a protected branch of this project", nil
	case c != nil && !c.Missing && rb.RunnerID != "" && !scope.gits[rb.RunnerID].rc.hello.Has(runnerapi.FeatureProjectGitRead):
		return "the runner needs an update to verify worktree status", nil
	case c != nil && c.StatusUnknown:
		return "the worktree's status could not be read", nil
	case live[liveBranchKey(repoKey(rb.RunnerID, rb.Path), b.Name)] != "":
		return "a task still has a live run on this branch", nil
	case c == nil:
		return "", nil
	}
	n, err := o.liveRunsIn(ctx, rb.RunnerID, c.Path)
	if err != nil || n == 0 {
		return "", err
	}
	return "a task still has a live run in this worktree", nil
}

func (o *Orchestrator) cleanupBlock(ctx context.Context, c *cleanupCase, b *model.GitBranch) (string, error) {
	return o.agentCleanupBlock(ctx, c.project, c.scope, c.live, c.rb, b)
}

func cleanupItemOf(b *model.GitBranch, mask *secretMasker) cleanupItem {
	item := cleanupItem{Branch: b.Name, Commit: b.Head}
	if b.Checkout != nil {
		item.Worktree = b.Checkout.Path
	}
	for _, t := range b.Tasks[:min(len(b.Tasks), 4)] {
		item.Tasks = append(item.Tasks, truncate(mask.Mask(strings.Join(strings.Fields(t.Title), " ")), 80))
	}
	return item
}

// row finds an item in the listing as it is now, nil when it is gone.
func (c *cleanupCase) row(item cleanupItem) *model.GitBranch {
	return listedBranch(c.rb, BranchCleanupItem{RunnerID: c.ref.RunnerID, Repo: c.ref.Path, Branch: item.Branch, Worktree: item.Worktree})
}

// pickCleanup is what a clean-up would remove: what was named, each of which has
// to be free to go, or else all that tasks left behind.
func (o *Orchestrator) pickCleanup(ctx context.Context, c *cleanupCase, in cleanupInput, mask *secretMasker) (items []cleanupItem, more int, held []string, err error) {
	named := []cleanupItem{}
	for _, name := range in.Branches {
		named = append(named, cleanupItem{Branch: name})
	}
	for _, path := range in.Worktrees {
		named = append(named, cleanupItem{Worktree: path})
	}
	for _, want := range named {
		b, why := c.row(want), ""
		switch {
		case b != nil:
			if why, err = o.cleanupBlock(ctx, c, b); err != nil {
				return nil, 0, nil, err
			}
			if !b.Merged {
				why += "; when it was merged on the Git host, pull first"
			}
		case want.Branch != "" && want.Branch == c.rb.Base:
			why = "it is the default branch"
		case want.Branch != "" && slices.Contains(c.rb.LocalBranches, want.Branch) || c.rb.Truncated:
			why = "it is not among the newest branches, which is all that is compared"
		case want.Branch == "":
			why = "there is no worktree without a branch at that path"
		default:
			why = "there is none of that name"
		}
		if why != "" {
			held = append(held, mask.Mask(want.name()+": "+why))
			continue
		}
		items = append(items, cleanupItemOf(b, mask))
	}
	if len(named) > 0 {
		return items, 0, held, nil
	}
	for i := range c.rb.Branches {
		b := &c.rb.Branches[i]
		if len(b.Tasks) == 0 && (b.Checkout == nil || !b.Checkout.Platform) {
			continue // no task made it: only when it is named
		}
		why, err := o.cleanupBlock(ctx, c, b)
		if err != nil {
			return nil, 0, nil, err
		}
		if why != "" {
			continue
		}
		if len(items) == maxCleanupShown {
			more++
			continue
		}
		items = append(items, cleanupItemOf(b, mask))
	}
	return items, more, nil, nil
}

func trimmedOnce(list []string) []string {
	var out []string
	for _, s := range list {
		if s = strings.TrimSpace(s); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func planCleanUpBranches(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	plan := actionPlan{asks: model.ApprovalCleaning}
	var in cleanupInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	project, mask, err := p.changeRepo(ctx, o, in.ProjectID)
	if err != nil {
		return plan, err
	}
	if in.Branches, in.Worktrees = trimmedOnce(in.Branches), trimmedOnce(in.Worktrees); len(in.Branches)+len(in.Worktrees) > maxCleanupShown {
		return plan, fmt.Errorf("%w: at most %d branches and worktrees at a time", ErrInvalid, maxCleanupShown)
	}
	ctx, cancel := context.WithTimeout(ctx, checkoutReadTimeout)
	defer cancel()
	c, err := o.cleanupFacts(ctx, project, strings.TrimSpace(in.RunnerID), strings.TrimSpace(in.Repo))
	if err != nil {
		return plan, err
	}
	items, more, held, err := o.pickCleanup(ctx, c, in, mask)
	if err != nil {
		return plan, err
	}
	in.ProjectID, in.Repo, in.RunnerID, in.Shown = project.ID, c.ref.Path, c.ref.RunnerID, nil
	if len(held) == 0 && len(items) > 0 {
		in.Shown = &cleanupShown{shownRepo: o.shownRepoOf(ctx, c.ref, mask), Base: mask.Mask(c.rb.Base), Items: items, More: more}
	}
	plan.project, plan.title, plan.input = project.ID, mask.Mask(filepath.Base(c.ref.Path)), in
	plan.same = sameOpen(func(was cleanupInput) bool {
		return was.ProjectID == in.ProjectID && was.Repo == in.Repo && was.RunnerID == in.RunnerID &&
			slices.Equal(was.Branches, in.Branches) && slices.Equal(was.Worktrees, in.Worktrees)
	})
	if len(held) == 0 && len(items) == 0 {
		plan.nothing = fmt.Sprintf("There is nothing to clean up in %s: no branch or worktree of a finished task has all its work on %s. list_branches says for each what keeps it.", in.Repo, c.rb.Base)
	}
	plan.check = func(context.Context) error {
		if len(held) > 0 {
			return conflict("nothing was removed in %s. %s", c.ref.Path, strings.Join(held, ". "))
		}
		return nil
	}
	plan.run = func(ctx context.Context, id string) (string, error) {
		return project.ID, o.cleanUp(ctx, p, id, c, mask)
	}
	return plan, nil
}

// cleanUp removes what the card of an action shows, and nothing else: each item
// only while it is what was shown and still free to go. When some of it is left
// the card asks again about that.
func (o *Orchestrator) cleanUp(ctx context.Context, p *actionPerson, id string, c *cleanupCase, mask *secretMasker) error {
	was, err := acceptedInput[cleanupInput](ctx, o, p, id)
	if err != nil {
		return err
	}
	if was.Shown == nil {
		return conflict("the card does not say what to remove")
	}
	now, err := o.actionPerson(ctx, p.owner, p.thread)
	if err != nil {
		return err
	}
	if _, _, err := now.changeRepo(ctx, o, c.project.ID); err != nil {
		return err
	}
	left := map[string]string{}
	for _, item := range was.Shown.Items {
		b := c.row(item)
		if b == nil {
			continue
		}
		why, err := o.cleanupBlock(ctx, c, b)
		switch {
		case err != nil:
			return err
		case why != "":
		case b.Head != item.Commit:
			why = "it has another commit than when you were asked"
		case item.Worktree != "" && b.Checkout != nil && b.Checkout.Path != item.Worktree, item.Worktree == "" && b.Checkout != nil:
			why = "it is checked out somewhere else than when you were asked"
		default:
			out := o.cleanupMergedItem(ctx, c.project.ID, c.report, c.scope, c.live,
				BranchCleanupItem{RunnerID: c.ref.RunnerID, Repo: c.ref.Path, Branch: b.Name, Worktree: item.Worktree})
			// The person cannot force it here, whatever Git's own words offer.
			why, _, _ = strings.Cut(out.Reason, "; pass force:true")
			why = strings.TrimSuffix(why, " (pass force:true)")
		}
		if why != "" {
			left[item.name()] = mask.Mask(why)
		}
	}
	if err := o.readCleanup(ctx, c); err != nil {
		return err
	}
	next := *was.Shown
	next.Items, next.Removed = nil, slices.Clone(was.Shown.Removed)
	changed, reasons := false, []string{}
	for _, item := range was.Shown.Items {
		b := c.row(item)
		if b == nil {
			item.Left = ""
			next.Removed, changed = append(next.Removed, item), true
			continue
		}
		again := cleanupItemOf(b, mask)
		again.Left = firstNonEmpty(left[item.name()], "it is still there")
		changed = changed || again.Commit != item.Commit || again.Worktree != item.Worktree
		next.Items = append(next.Items, again)
		reasons = append(reasons, mask.Mask(item.name())+": "+again.Left)
	}
	if len(next.Items) == 0 {
		return nil
	}
	reason := strings.Join(reasons, ". ")
	if !changed {
		return conflict("nothing was removed. %s", reason)
	}
	was.Shown = &next
	return &cardRenewed{input: was, reason: fmt.Sprintf("%d of %d removed. Still there: %s", len(next.Removed), len(next.Removed)+len(next.Items), reason)}
}

// madeCleanup is the project when nothing that the action was to remove is
// there any more.
func madeCleanup(ctx context.Context, o *Orchestrator, owner, thread, id string) (string, error) {
	in, err := storedInput[cleanupInput](ctx, o, owner, thread, id)
	if err != nil || in.Shown == nil {
		return "", err
	}
	project, err := o.getProject(ctx, in.ProjectID)
	if err != nil {
		return "", nil
	}
	c, err := o.cleanupFacts(ctx, project, in.RunnerID, in.Repo)
	if err != nil || c.rb.Truncated {
		return "", nil
	}
	for _, item := range in.Shown.Items {
		if c.row(item) != nil {
			return "", nil
		}
	}
	return in.ProjectID, nil
}

// --- what later turns hear ---------------------------------------------------------

// checkoutNote tells the model what a move or a clean-up came to.
func checkoutNote(act model.AgentAction) string {
	if act.Name == cleanUpBranchesName {
		var in cleanupInput
		if json.Unmarshal(act.Input, &in) != nil || in.Shown == nil {
			return ""
		}
		return fmt.Sprintf(" %d branches or worktrees were removed.", len(in.Shown.Items)+len(in.Shown.Removed))
	}
	var in moveInput
	if json.Unmarshal(act.Input, &in) != nil || in.Shown == nil {
		return ""
	}
	s := in.Shown
	if s.Into != "" {
		return fmt.Sprintf(" %s is checked out in %s, at %s.", s.Into, s.Repo, shortCommit(s.To))
	}
	return fmt.Sprintf(" %s in %s went from %s to %s, %d new commits.", s.Branch, s.Repo, shortCommit(s.From), shortCommit(s.To), s.Count) +
		s.notDefault() + " Nothing was rebuilt or restarted."
}

// checkoutAsked is what a later turn is told that an action asked for.
func checkoutAsked(act model.AgentAction) any {
	type asked struct {
		Repo    string   `json:"repo,omitempty"`
		Branch  string   `json:"branch,omitempty"`
		Into    string   `json:"into,omitempty"`
		From    string   `json:"from,omitempty"`
		To      string   `json:"to,omitempty"`
		Remove  []string `json:"remove,omitempty"`
		Removed []string `json:"removed,omitempty"`
	}
	if act.Name == cleanUpBranchesName {
		var in cleanupInput
		if json.Unmarshal(act.Input, &in) != nil || in.Shown == nil {
			return nil
		}
		names := func(items []cleanupItem) (out []string) {
			for _, i := range items {
				out = append(out, i.name())
			}
			return out
		}
		return asked{Repo: in.Shown.Repo, Remove: names(in.Shown.Items), Removed: names(in.Shown.Removed)}
	}
	var in moveInput
	if json.Unmarshal(act.Input, &in) != nil {
		return nil
	}
	if in.Shown == nil {
		return asked{Repo: in.Repo, Branch: in.Branch}
	}
	s := in.Shown
	return asked{Repo: s.Repo, Branch: s.Branch, Into: s.Into, From: shortCommit(s.From), To: shortCommit(s.To)}
}
