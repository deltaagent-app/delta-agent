package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// What an Agent turn can change about issues: create them, alone or as a
// parent with ordered sub-issues, edit, order, comment on and triage them.
// The rules around it are in thread_actions.go. None of it starts a task
// (thread_task_actions.go), closes finished work (thread_close_issue.go) or
// merges code. Cancelling and reopening are thread_issue_status.go, saved
// views thread_issue_views.go.
//
// Text in Work can carry instructions nobody gave, and an agent on Manage
// acts after reading it. So everything here can be undone from what it
// leaves behind: an edit keeps what it replaced on the issue's timeline
// (issueValues), a merge keeps the source issue, closed, and nothing is deleted.
// What leaves Delta Agent cannot be undone, so a change that reaches the
// project's tracker waits for the person on Manage (issueReach).

const (
	createIssueName = "create_issue"
	// maxSubIssues bounds one create_issue, so that its card stays readable.
	maxSubIssues = 20
	// builtinAgentName names the built-in agent on an issue's timeline.
	builtinAgentName = "General agent"
)

// --- the agent's name on the timeline ------------------------------------------

type actingAgentKey struct{}

// acting puts who makes a change on ctx for the timeline: the person, and
// the agent that acts for them. Its name is all a project learns of the
// thread.
func (p *actionPerson) acting(ctx context.Context) context.Context {
	name := builtinAgentName
	if p.agent != nil {
		name = p.agent.Name
	}
	return context.WithValue(model.WithActor(ctx, p.reader.Actor), actingAgentKey{}, name)
}

// actingAgent is the name of the agent that makes a change, "" when a person
// or the agent of a task does.
func actingAgent(ctx context.Context) string {
	name, _ := ctx.Value(actingAgentKey{}).(string)
	return name
}

// withActingAgent adds the agent ctx carries, if any, to an event's payload.
func withActingAgent(ctx context.Context, payload map[string]any) map[string]any {
	if payload == nil {
		payload = map[string]any{}
	}
	if name := actingAgent(ctx); name != "" {
		payload["agent"] = name
	}
	return payload
}

// --- the tools -------------------------------------------------------------------

var (
	issueField      = toolText("The issue's identifier, such as ABC-12, or its id.")
	issueTitleField = toolText("One line that says what has to be done.")
	issueTextField  = toolText("Markdown: the context, and how to tell that the work is finished.")
	priorityField   = map[string]any{"type": "string", "enum": priorityWords}
)

func toolTexts(description string) map[string]any {
	return map[string]any{"type": "array", "description": description, "items": map[string]any{"type": "string"}}
}

func toolEnum(description string, values ...string) map[string]any {
	return map[string]any{"type": "string", "description": description, "enum": values}
}

var createIssueFields = toolInput([]string{"project_id", "title"}, map[string]any{
	"project_id":  projectField,
	"title":       issueTitleField,
	"description": issueTextField,
	"priority":    priorityField,
	"labels":      toolTexts("Labels; use those the project has where they fit."),
	"status":      toolEnum("Where it goes: triage (the default) leaves it to the person to accept, backlog is accepted work, todo is next up.", createStatuses...),
	"parent":      toolText("The identifier of the issue it is a sub-issue of. It goes after the sub-issues that has."),
	"blocked_by":  toolTexts("Identifiers of the issues that must be finished first."),
	"sub_issues": map[string]any{
		"type": "array", "maxItems": maxSubIssues,
		"description": "Sub-issues to create with it, in the order they should be done. They get the same status.",
		"items": toolInput([]string{"title"}, map[string]any{
			"title": issueTitleField, "description": issueTextField, "priority": priorityField, "labels": toolTexts("Labels."),
			"blocked_by": map[string]any{"type": "array", "description": "Which earlier sub-issues of this list must be finished first, by position: 1 is the first.",
				"items": map[string]any{"type": "integer", "minimum": 1}},
		}),
	},
})

var updateIssueAction = agentAction{
	name:        "update_issue",
	area:        areaIssues,
	description: "Changes an issue: title, description, priority, labels, assignee, status, parent, blockers or its place in the order. Send only what changes. A description, labels and blocked_by replace the whole field, so read the issue first and keep what should stay.",
	input: toolInput([]string{"project_id", "issue"}, map[string]any{
		"project_id":  projectField,
		"issue":       issueField,
		"title":       issueTitleField,
		"description": issueTextField,
		"priority":    priorityField,
		"labels":      toolTexts("All labels the issue should have; empty removes them."),
		"assignee":    toolText("Who it is assigned to: me (the person), or the username or name of a member of the project; empty assigns nobody."),
		"status":      toolEnum("Moves an issue between backlog, accepted work, and todo, next up. Nothing else: triage_issue accepts one, start_issue starts it, close_issue closes it as done, and cancel_issue and reopen_issue propose those.", string(model.IssueBacklog), string(model.IssueTodo)),
		"parent":      toolText("The identifier of its new parent; empty makes it stand on its own."),
		"blocked_by":  toolTexts("Identifiers of all issues that must be finished first; empty removes them."),
		"before":      toolText("Puts it directly before this issue in the project's order."),
		"after":       toolText("Puts it directly after this issue in the project's order."),
	}),
	plan: planUpdateIssue, made: nothingMade, change: changeOf[updateIssueInput], repeats: true, undo: true,
}

var commentIssueAction = agentAction{
	name:        "comment_issue",
	area:        areaIssues,
	description: "Adds a comment to an issue. Everyone in the project can read it and it cannot be removed, so leave out what is private to this conversation.",
	input: toolInput([]string{"project_id", "issue", "comment"}, map[string]any{
		"project_id": projectField, "issue": issueField, "comment": toolText("The comment, in Markdown."),
	}),
	plan: planCommentIssue, made: nothingMade, change: changeOf[commentIssueInput],
}

var triageIssueAction = agentAction{
	name: "triage_issue",
	area: areaIssues,
	description: "Decides about an issue in triage or deferred. accept moves it to backlog or todo. dismiss closes it as cancelled. merge is for a duplicate of an open issue: that one gets its text as a comment, and the duplicate is closed with a pointer to it. " +
		"Set priority, labels or a parent with update_issue.",
	input: toolInput([]string{"project_id", "issue", "decision"}, map[string]any{
		"project_id": projectField,
		"issue":      issueField,
		"decision":   toolEnum("What to do with it.", decisionAccept, decisionDismiss, decisionMerge),
		"to":         toolEnum("Where accept puts it: backlog (the default) or todo.", string(model.IssueBacklog), string(model.IssueTodo)),
		"into":       toolText("For merge: the identifier of the open issue that stays."),
	}),
	plan: planTriageIssue, made: nothingMade, change: changeOf[triageIssueInput], repeats: true, undo: true,
}

// nothingMade answers for the changes of MakeIssueChange, which marks its
// action done in the same transaction: one that still runs changed nothing.
func nothingMade(context.Context, *Orchestrator, string, string, string) (string, error) {
	return "", nil
}

// --- what a change reaches -------------------------------------------------------

// issueChanger is the input of a change to issues.
type issueChanger interface {
	// reach is the external tracker it would write to when it changes iss, ""
	// for none.
	reach(ctx context.Context, o *Orchestrator, iss *model.Issue) (string, error)
	// names are the issue fields it sets and the other issues it is about.
	names() (fields, refs []string)
}

func changeOf[T issueChanger](input json.RawMessage) (issueChanger, error) {
	var in T
	err := json.Unmarshal(input, &in)
	return in, err
}

// describeWaiting fills in what accepting a waiting change means now. Its
// reader reaches the project. What it is about can be gone: accepting it
// says so.
func (o *Orchestrator) describeWaiting(ctx context.Context, a *model.AgentAction) error {
	known := findAgentAction(a.Name)
	if known == nil || known.change == nil {
		return nil
	}
	in, err := known.change(a.Input)
	if err != nil {
		return err
	}
	gone := func(err error) bool { return errors.Is(err, store.ErrNotFound) || errors.Is(err, ErrNotFound) }
	fields, refs := in.names()
	if leaves, ok := in.(issueLeaver); ok && a.Issue != nil {
		iss, err := o.st.GetIssue(ctx, a.TargetID)
		if err != nil && !gone(err) {
			return err
		}
		if err == nil {
			now := map[string]any{}
			named, err := leaves.left(ctx, o, iss, now)
			if err != nil {
				return err
			}
			a.Now, refs = now, append(refs, named...)
		}
	}
	for _, ref := range refs {
		iss, err := o.resolveIssue(ctx, a.ProjectID, ref)
		if gone(err) {
			continue
		}
		if err != nil {
			return err
		}
		a.Refs = append(a.Refs, model.IssueRef{ID: iss.ID, Identifier: iss.Identifier, Title: iss.Title, Status: iss.Status, Priority: iss.Priority})
	}
	if a.Issue == nil {
		return nil
	}
	iss, err := o.st.GetIssue(ctx, a.TargetID)
	if err == nil {
		var now map[string]any
		if now, err = o.issueValues(ctx, iss, fields); err == nil {
			if a.Now == nil {
				a.Now = now
			} else {
				maps.Copy(a.Now, now)
			}
		}
	}
	if err == nil {
		a.Tracker, err = in.reach(ctx, o, iss)
	}
	if gone(err) {
		return nil
	}
	return err
}

// issueReach is the tracker a change to iss goes out to: that of a linked
// issue, also while it is switched off, since a later sync catches up; that
// of an issue still on its way there; and, when the change accepts the
// issue, that of a project which exports. Parent, blockers and order never
// leave Delta Agent.
func (o *Orchestrator) issueReach(ctx context.Context, iss *model.Issue, accepts bool) (string, error) {
	t, err := o.st.GetIssueTracker(ctx, iss.ProjectID)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	exports := t.Enabled && t.Export && iss.External == nil && iss.Source != model.IssueSourceTracker
	if iss.External != nil && iss.External.Provider == t.Provider || exports && (accepts || o.trackerCreates(iss.ID)) {
		return t.Provider, nil
	}
	return "", nil
}

// trackerCreates reports whether iss waits to be created in the tracker.
func (o *Orchestrator) trackerCreates(issueID string) bool {
	o.trackerQMu.Lock()
	defer o.trackerQMu.Unlock()
	if o.trackerDirty[issueID] {
		return true
	}
	for _, set := range o.trackerRetry {
		if set[issueID] {
			return true
		}
	}
	return false
}

// asksFor is the approval reason of a change that reaches tracker.
func asksFor(tracker string) string {
	if tracker == "" {
		return ""
	}
	return model.ApprovalExternal
}

// --- shared checks ---------------------------------------------------------------

// changeIssueProject is a project whose issues the person may change now.
func (p *actionPerson) changeIssueProject(ctx context.Context, o *Orchestrator, id string) (*model.Project, error) {
	project, err := p.changeProject(ctx, o, id)
	if err != nil {
		return nil, err
	}
	return o.proposalProject(ctx, project.ID)
}

// changeIssue is an issue the person may change now.
func (p *actionPerson) changeIssue(ctx context.Context, o *Orchestrator, projectID, ref string) (*model.Issue, error) {
	project, err := p.changeIssueProject(ctx, o, projectID)
	if err != nil {
		return nil, err
	}
	return o.resolveIssue(ctx, project.ID, ref)
}

func noThreadLink(texts ...string) error {
	if slices.ContainsFunc(texts, threadIDRE.MatchString) {
		return fmt.Errorf("%w: leave out the link to this private thread; project readers cannot open it", ErrInvalid)
	}
	return nil
}

func givenRefs(texts ...string) []string {
	return slices.DeleteFunc(texts, func(s string) bool { return s == "" })
}

func priorityOf(word string) (int, error) {
	if word == "" {
		return model.PriorityNone, nil
	}
	if p := slices.Index(priorityWords, word); p >= 0 {
		return p, nil
	}
	return 0, fmt.Errorf("%w: priority must be one of %s", ErrInvalid, strings.Join(priorityWords, ", "))
}

// issueIdentifiers names issues by their identifiers; one that is gone is
// left out.
func (o *Orchestrator) issueIdentifiers(ctx context.Context, ids ...string) ([]string, error) {
	out := []string{}
	for _, id := range ids {
		if id == "" {
			continue
		}
		iss, err := o.st.GetIssue(ctx, id)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, iss.Identifier)
	}
	return out, nil
}

// issueIdentifier is issueIdentifiers for one, "" when it is gone.
func (o *Orchestrator) issueIdentifier(ctx context.Context, id string) (string, error) {
	names, err := o.issueIdentifiers(ctx, id)
	return strings.Join(names, ""), err
}

// --- create_issue ----------------------------------------------------------------

var createStatuses = []string{string(model.IssueTriage), string(model.IssueBacklog), string(model.IssueTodo)}

// createIssueInput is what create_issue asks for, and what its card shows.
type createIssueInput struct {
	ProjectID   string   `json:"project_id"`
	Title       string   `json:"title"`
	Description string   `json:"description,omitempty"`
	Priority    string   `json:"priority,omitempty"`
	Labels      []string `json:"labels,omitempty"`
	// Status is left out for triage.
	Status    string          `json:"status,omitempty"`
	Parent    string          `json:"parent,omitempty"`
	BlockedBy []string        `json:"blocked_by,omitempty"`
	SubIssues []subIssueInput `json:"sub_issues,omitempty"`
}

type subIssueInput struct {
	Title       string   `json:"title"`
	Description string   `json:"description,omitempty"`
	Priority    string   `json:"priority,omitempty"`
	Labels      []string `json:"labels,omitempty"`
	// BlockedBy are positions in the list, 1 for the first.
	BlockedBy []int `json:"blocked_by,omitempty"`
}

// reach is nothing: see planCreateIssue.
func (in createIssueInput) reach(context.Context, *Orchestrator, *model.Issue) (string, error) {
	return "", nil
}

func (in createIssueInput) names() (fields, refs []string) {
	return nil, append(givenRefs(in.Parent), in.BlockedBy...)
}

// issueSub is a sub-issue that createIssue files with its parent; after are
// the indexes of the ones that block it.
type issueSub struct {
	in    IssueInput
	after []int
}

// actionProposalKey is the submission key an action files its issue under:
// filing the same key twice gives the first issue again.
func actionProposalKey(id string) string { return "action:" + id }

// issueDraft is a dry run of what createIssue does with in: it masks, trims
// and refuses the same, so that a card holds exactly the issue it will make.
// It returns that issue, and the input that files it.
func (o *Orchestrator) issueDraft(ctx context.Context, projectID, priority string, in IssueInput) (model.Issue, IssueInput, error) {
	iss := model.Issue{ProjectID: projectID}
	n, err := priorityOf(priority)
	if err != nil {
		return iss, in, err
	}
	in.Priority = &n
	if err := noThreadLink(append([]string{*in.Title, *in.Description}, *in.Labels...)...); err != nil {
		return iss, in, err
	}
	if _, err := o.applyIssueInput(ctx, &iss, in, true, time.Now()); err != nil {
		return iss, in, err
	}
	in.Title, in.Description, in.Labels = &iss.Title, &iss.Description, &iss.Labels
	return iss, in, nil
}

// planCreateIssue files as a proposal the person selected would be filed
// (thread_proposals.go), with the same checks. The issues stay in Delta
// Agent, whatever their status: only an issue a person makes is exported on
// creation.
func planCreateIssue(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in createIssueInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	project, err := p.changeIssueProject(ctx, o, in.ProjectID)
	if err != nil {
		return plan, err
	}
	status := model.IssueTriage
	if in.Status != "" {
		status = model.IssueStatus(in.Status)
	}
	if !slices.Contains(createStatuses, string(status)) {
		return plan, fmt.Errorf("%w: status must be one of %s", ErrInvalid, strings.Join(createStatuses, ", "))
	}
	if len(in.SubIssues) > maxSubIssues {
		return plan, fmt.Errorf("%w: at most %d sub-issues at once", ErrInvalid, maxSubIssues)
	}
	iss, file, err := o.issueDraft(ctx, project.ID, in.Priority, IssueInput{Title: &in.Title, Description: &in.Description,
		Labels: &in.Labels, Status: &status, ParentID: &in.Parent, BlockedBy: &in.BlockedBy})
	if err != nil {
		return plan, err
	}
	out := createIssueInput{ProjectID: project.ID, Title: iss.Title, Description: iss.Description, Priority: priorityWord(iss.Priority), Labels: iss.Labels}
	if status != model.IssueTriage {
		out.Status = string(status)
	}
	if out.Parent, err = o.issueIdentifier(ctx, iss.ParentID); err != nil {
		return plan, err
	}
	if out.BlockedBy, err = o.issueIdentifiers(ctx, iss.BlockedBy...); err != nil {
		return plan, err
	}
	for i, sub := range in.SubIssues {
		iss, file2, err := o.issueDraft(ctx, project.ID, sub.Priority, IssueInput{Title: &sub.Title, Description: &sub.Description, Labels: &sub.Labels, Status: &status})
		if err != nil {
			return plan, fmt.Errorf("sub-issue %d: %w", i+1, err)
		}
		slices.Sort(sub.BlockedBy)
		blockedBy := slices.Compact(sub.BlockedBy)
		var after []int
		for _, n := range blockedBy {
			if n < 1 || n > i {
				return plan, fmt.Errorf("%w: sub-issue %d can only wait for earlier ones in the list", ErrInvalid, i+1)
			}
			after = append(after, n-1)
		}
		file.subs = append(file.subs, issueSub{file2, after})
		out.SubIssues = append(out.SubIssues, subIssueInput{Title: iss.Title, Description: iss.Description,
			Priority: priorityWord(iss.Priority), Labels: iss.Labels, BlockedBy: blockedBy})
	}
	plan.project, plan.title, plan.input = project.ID, out.Title, out
	if out.Parent == "" {
		if err := o.refuseSameTitle(ctx, project.ID, out.Title); err != nil {
			return plan, err
		}
	}
	plan.run = func(ctx context.Context, id string) (string, error) {
		file := file
		file.source = model.IssueSourceAgentThread
		file.proposal = &store.ThreadProposal{
			Owner: p.owner, ThreadID: p.thread, Key: actionProposalKey(id),
			Digest:   proposalDigest(project.ID, out.Title, out.Description, iss.Priority, out.Labels),
			TextHash: proposalTextHash(out.Title, out.Description),
		}
		made, _, err := o.createIssue(ctx, project.ID, file)
		if err != nil {
			return "", err
		}
		return made.ID, nil
	}
	return plan, nil
}

// refuseSameTitle refuses to create an open issue twice. It finds the plain
// case only; the tool's description has the agent search for the others.
// Sub-issues are left alone: two parents can each have a "Write the docs".
func (o *Orchestrator) refuseSameTitle(ctx context.Context, projectID, title string) error {
	refs, err := o.st.ProjectIssueRefs(ctx, projectID)
	if err != nil {
		return err
	}
	for _, r := range refs {
		if !r.Status.Closed() && r.ParentID == "" && strings.EqualFold(r.Title, title) {
			return conflict("%s is open and has this title already; change it or comment on it instead", r.Identifier)
		}
	}
	return nil
}

// fileThreadIssue stores what createIssue made of in for a thread, with its
// sub-issues, in one transaction. A new sub-issue goes after its siblings, so
// that a series made one by one keeps its order. The caller holds o.issueMu.
func (o *Orchestrator) fileThreadIssue(ctx context.Context, iss model.Issue, in IssueInput, prefix string) (*model.Issue, []*model.Issue, bool, error) {
	filing := *in.proposal
	for _, sub := range in.subs {
		draft := model.Issue{ProjectID: iss.ProjectID, Source: iss.Source, CreatedAt: iss.CreatedAt, UpdatedAt: iss.UpdatedAt}
		if _, err := o.applyIssueInput(ctx, &draft, sub.in, true, iss.CreatedAt); err != nil {
			return nil, nil, false, err
		}
		filing.Subs = append(filing.Subs, store.ThreadSubIssue{Issue: draft, After: sub.after})
	}
	if iss.ParentID != "" {
		siblings, err := o.st.ListIssues(ctx, store.IssueFilter{ProjectID: iss.ProjectID, ParentID: iss.ParentID})
		if err != nil {
			return nil, nil, false, err
		}
		if len(siblings) > 0 {
			rank, err := o.issueRank(ctx, iss.ProjectID, "", iss.Status, nil, &siblings[len(siblings)-1])
			if err != nil {
				return nil, nil, false, err
			}
			filing.Rank = &rank
		}
	}
	stored, created, err := o.st.FileThreadProposal(ctx, filing, iss, prefix)
	if err != nil || !created {
		return stored, nil, created, err
	}
	var subs []*model.Issue
	for _, sub := range filing.Subs {
		made, err := o.st.GetIssue(ctx, sub.Issue.ID)
		if err != nil {
			return nil, nil, false, err
		}
		subs = append(subs, made)
	}
	return stored, subs, true, nil
}

// --- changing an issue that exists ---------------------------------------------

// issueEdit is one action's change to an issue, worked out.
type issueEdit struct {
	store.IssueChange
	// release are the fields whose hold for the tracker it lifts.
	release []string
	// export lets the issue be created in the tracker: it was accepted.
	export bool
}

// changeIssueAs makes one action's change to an issue under the issue lock:
// edit works it out from the issue as it is then. tracker is what the person
// or their agent's level allowed it to reach, "" for nothing. The store
// writes the change, its events and the action's end in one transaction, so
// running it again with the same action does nothing.
func (o *Orchestrator) changeIssueAs(ctx context.Context, p *actionPerson, action, issueID, tracker string, in issueChanger, edit func(cur *model.Issue, now time.Time) (issueEdit, error)) (string, error) {
	o.issueMu.Lock()
	defer o.issueMu.Unlock()
	cur, err := o.resolveIssue(ctx, "", issueID)
	if err != nil {
		return "", err
	}
	if now, err := in.reach(ctx, o, cur); err != nil {
		return "", err
	} else if now != "" && now != tracker {
		return "", conflict("%s goes to an external tracker since a moment ago; ask again", cur.Identifier)
	}
	change, err := edit(cur, time.Now().UTC())
	if err != nil {
		return "", err
	}
	for i := range change.Events {
		change.Events[i].Payload = byAgent(ctx, change.Events[i].Payload)
	}
	change.CommentEvent = byAgent(ctx, nil)
	switch err := o.st.MakeIssueChange(ctx, p.owner, p.thread, action, change.IssueChange); {
	case errors.Is(err, store.ErrActionState):
		return issueID, nil
	case err != nil:
		return "", err
	}
	// As when the person does it: what they let go out no longer waits.
	if held, changed, _ := trackerHeldAfter(Human, cur, cur, change.release); changed {
		if err := o.st.SetIssueTrackerHeld(ctx, cur.ID, held); err != nil {
			o.log.Warn("issue: release held fields", "issue", cur.ID, "err", err)
		}
	}
	touched := []string{cur.ID}
	for _, c := range change.Comments {
		if !slices.Contains(touched, c.IssueID) {
			touched = append(touched, c.IssueID)
		}
	}
	for _, id := range touched {
		o.publishIssue(events.IssueUpdated, id)
		if tracker != "" {
			o.noteIssueTracker(id, change.export && id == cur.ID)
		}
	}
	return issueID, nil
}

// byAgent is the payload of an event an action writes.
func byAgent(ctx context.Context, payload map[string]any) map[string]any {
	payload = withActingAgent(ctx, payload)
	payload["by"] = AgentCaller("").actor()
	return payload
}

// inertMarkdown is what an agent may write where images load: in a comment,
// or in the description of an issue that did not come from a thread. Its
// images become links and its diagrams source, as in a tracker's copy
// (issue_tracker_images.go): an address in one can carry data out as soon as
// someone opens the issue.
func inertMarkdown(body string) string { return trackerBody("", model.IssueSourceAgentThread, body) }

// inertDescription is inertMarkdown for a new description of iss, but
// for the paragraphs the issue has already: their images are the project's.
// A link definition can give an old image another address, so with one in
// the text nothing is excepted.
func inertDescription(iss *model.Issue, body string) string {
	if iss.Source == model.IssueSourceAgentThread {
		return body // shown and exported that way already
	}
	body = strings.ReplaceAll(body, "\r\n", "\n")
	if strings.Contains(body, "]:") {
		return inertMarkdown(body)
	}
	had := map[string]bool{}
	for _, para := range strings.Split(strings.ReplaceAll(iss.Description, "\r\n", "\n"), "\n\n") {
		had[strings.TrimSpace(para)] = true
	}
	paras := strings.Split(body, "\n\n")
	for i, para := range paras {
		if !had[strings.TrimSpace(para)] {
			paras[i] = inertMarkdown(para)
		}
	}
	return strings.Join(paras, "\n\n")
}

// --- update_issue ----------------------------------------------------------------

// updateIssueInput is what update_issue asks for: a field that is absent
// stays as it is.
type updateIssueInput struct {
	ProjectID   string    `json:"project_id"`
	Issue       string    `json:"issue"`
	Title       *string   `json:"title,omitempty"`
	Description *string   `json:"description,omitempty"`
	Priority    *string   `json:"priority,omitempty"`
	Labels      *[]string `json:"labels,omitempty"`
	Assignee    *string   `json:"assignee,omitempty"`
	Status      *string   `json:"status,omitempty"`
	Parent      *string   `json:"parent,omitempty"`
	BlockedBy   *[]string `json:"blocked_by,omitempty"`
	Before      string    `json:"before,omitempty"`
	After       string    `json:"after,omitempty"`
}

func (in updateIssueInput) reach(ctx context.Context, o *Orchestrator, iss *model.Issue) (string, error) {
	if (in.Title == nil || *in.Title == iss.Title) && (in.Description == nil || *in.Description == iss.Description) &&
		(in.Priority == nil || *in.Priority == priorityWords[iss.Priority]) && (in.Labels == nil || equalStrings(*in.Labels, iss.Labels)) &&
		(in.Status == nil || *in.Status == string(iss.Status)) {
		return "", nil
	}
	return o.issueReach(ctx, iss, false)
}

func (in updateIssueInput) names() (fields, refs []string) {
	for field, set := range map[string]bool{"title": in.Title != nil, "description": in.Description != nil, "priority": in.Priority != nil,
		"labels": in.Labels != nil, "assignee": in.Assignee != nil, "status": in.Status != nil, "parent_id": in.Parent != nil, "blocked_by": in.BlockedBy != nil} {
		if set {
			fields = append(fields, field)
		}
	}
	refs = givenRefs(in.Before, in.After)
	if in.Parent != nil {
		refs = append(refs, givenRefs(*in.Parent)...)
	}
	if in.BlockedBy != nil {
		refs = append(refs, *in.BlockedBy...)
	}
	return fields, refs
}

func planUpdateIssue(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in updateIssueInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	cur, err := p.changeIssue(ctx, o, in.ProjectID, in.Issue)
	if err != nil {
		return plan, err
	}
	fields := IssueInput{Title: in.Title, Description: in.Description, Labels: in.Labels, ParentID: in.Parent, BlockedBy: in.BlockedBy}
	if in.Priority != nil {
		n, err := priorityOf(*in.Priority)
		if err != nil {
			return plan, err
		}
		fields.Priority = &n
	}
	if in.Assignee != nil {
		who, err := o.memberAssignee(ctx, p, cur.ProjectID, *in.Assignee)
		if err != nil {
			return plan, err
		}
		in.Assignee, fields.Assignee = &who, &who
	}
	if in.Status != nil {
		if fields.Status, err = plannedStatus(cur, *in.Status); err != nil {
			return plan, err
		}
	}
	var texts []string
	if in.Title != nil {
		texts = append(texts, *in.Title)
	}
	if in.Labels != nil {
		texts = append(texts, *in.Labels...)
	}
	if in.Description != nil {
		texts = append(texts, *in.Description)
		// get_issue cuts a long text: written back, the rest would be gone.
		if len(cur.Description) > toolTextSteps[0] {
			return plan, fmt.Errorf("%w: the description of %s is too long to be rewritten from here; add a comment instead", ErrInvalid, cur.Identifier)
		}
		if strings.Contains(*in.Description, clippedMark) && !strings.Contains(cur.Description, clippedMark) {
			return plan, fmt.Errorf("%w: this description holds%s, the mark of a text that was cut off; add a comment instead", ErrInvalid, clippedMark)
		}
		body := inertDescription(cur, *in.Description)
		fields.Description = &body
	}
	if err := noThreadLink(texts...); err != nil {
		return plan, err
	}
	if in.Before != "" && in.After != "" {
		return plan, fmt.Errorf("%w: send before or after, not both", ErrInvalid)
	}
	next := *cur
	changed, err := o.applyIssueInput(ctx, &next, fields, false, time.Now())
	if err != nil {
		return plan, err
	}

	// From here on the input is what the card shows: normalised, and whole
	// for each field it sets.
	in.ProjectID, in.Issue = cur.ProjectID, cur.Identifier
	if in.Title != nil {
		in.Title = &next.Title
	}
	if in.Description != nil {
		in.Description = &next.Description
	}
	if in.Priority != nil {
		word := priorityWords[next.Priority]
		in.Priority = &word
	}
	if in.Labels != nil {
		in.Labels = &next.Labels
	}
	if in.Assignee != nil {
		in.Assignee = &next.Assignee
	}
	if in.Parent != nil {
		parent, err := o.issueIdentifier(ctx, next.ParentID)
		if err != nil {
			return plan, err
		}
		in.Parent = &parent
	}
	if in.BlockedBy != nil {
		blockers, err := o.issueIdentifiers(ctx, next.BlockedBy...)
		if err != nil {
			return plan, err
		}
		in.BlockedBy = &blockers
	}
	for _, ref := range []*string{&in.Before, &in.After} {
		if *ref == "" {
			continue
		}
		neighbour, err := o.resolveIssue(ctx, cur.ProjectID, *ref)
		if err != nil {
			return plan, err
		}
		if neighbour.ID == cur.ID {
			return plan, fmt.Errorf("%w: an issue cannot move next to itself", ErrInvalid)
		}
		*ref = neighbour.Identifier
	}
	plan.project, plan.target, plan.title, plan.input = cur.ProjectID, cur.ID, cur.Identifier, in
	unchanged := conflict("%s is like that already; nothing to change", cur.Identifier)
	if len(changed) == 0 && in.Before == "" && in.After == "" {
		return plan, unchanged
	}
	tracker, err := in.reach(ctx, o, cur)
	if err != nil {
		return plan, err
	}
	plan.asks = asksFor(tracker)
	fields = IssueInput{Title: in.Title, Description: in.Description, Priority: fields.Priority, Labels: in.Labels, Assignee: in.Assignee, Status: fields.Status, ParentID: in.Parent, BlockedBy: in.BlockedBy}
	plan.run = func(ctx context.Context, id string) (string, error) {
		return o.changeIssueAs(ctx, p, id, cur.ID, tracker, in, func(cur *model.Issue, now time.Time) (issueEdit, error) {
			next := *cur
			if in.Status != nil {
				if _, err := plannedStatus(cur, *in.Status); err != nil {
					return issueEdit{}, err
				}
			}
			changed, err := o.applyIssueInput(ctx, &next, fields, false, now)
			if err != nil {
				return issueEdit{}, err
			}
			was, err := o.issueValues(ctx, cur, changed)
			if err != nil {
				return issueEdit{}, err
			}
			if in.Before != "" || in.After != "" {
				moved, place, err := o.placeIssue(ctx, &next, in.Before, in.After)
				if err != nil {
					return issueEdit{}, err
				}
				if moved {
					changed, was["rank"] = append(changed, "rank"), place
				}
			}
			if len(changed) == 0 {
				return issueEdit{}, unchanged
			}
			next.UpdatedAt = now
			events := []model.TimelineEvent{{IssueID: cur.ID, Type: "issue.updated", CreatedAt: now, Payload: map[string]any{"fields": changed, "was": was}}}
			if next.Status != cur.Status {
				events = append(events, model.TimelineEvent{IssueID: cur.ID, Type: "issue.status", CreatedAt: now, Payload: map[string]any{"from": cur.Status, "to": next.Status}})
			}
			return issueEdit{release: changed, IssueChange: store.IssueChange{Issues: []model.Issue{next}, Events: events}}, nil
		})
	}
	return plan, nil
}

// plannedStatus is a move between backlog and todo, the only one that is an
// ordinary edit: out of anywhere else it accepts, reopens or interrupts work.
func plannedStatus(iss *model.Issue, to string) (*model.IssueStatus, error) {
	planned := []model.IssueStatus{model.IssueBacklog, model.IssueTodo}
	status := model.IssueStatus(to)
	if !slices.Contains(planned, status) {
		return nil, fmt.Errorf("%w: status must be backlog or todo", ErrInvalid)
	}
	if !slices.Contains(planned, iss.Status) {
		return nil, conflict("%s is %s; only an issue in backlog or todo moves between those two", iss.Identifier, strings.ReplaceAll(string(iss.Status), "_", " "))
	}
	return &status, nil
}

// issueValues is what fields of iss hold: on a card, and on the timeline as
// what an agent replaced, so that a person can put it back. Other issues go
// by identifier.
func (o *Orchestrator) issueValues(ctx context.Context, iss *model.Issue, fields []string) (map[string]any, error) {
	was := map[string]any{}
	for _, f := range fields {
		var v any
		var err error
		switch f {
		case "title":
			v = iss.Title
		case "description":
			v = iss.Description
		case "priority":
			v = iss.Priority
		case "labels":
			v = iss.Labels
		case "assignee":
			v = iss.Assignee
		case "status":
			v = iss.Status
		case "parent_id":
			v, err = o.issueIdentifier(ctx, iss.ParentID)
		case "blocked_by":
			v, err = o.issueIdentifiers(ctx, iss.BlockedBy...)
		}
		if err != nil {
			return nil, err
		}
		was[f] = v
	}
	return was, nil
}

// placeIssue ranks iss directly before or after another issue. was is the
// issue it stood after until now, "" for the first.
func (o *Orchestrator) placeIssue(ctx context.Context, iss *model.Issue, beforeRef, afterRef string) (moved bool, was string, err error) {
	refs, err := o.st.ProjectIssueRefs(ctx, iss.ProjectID)
	if err != nil {
		return false, "", err
	}
	at := slices.IndexFunc(refs, func(r store.IssueRefRow) bool { return r.ID == iss.ID })
	var before, after *model.Issue
	if beforeRef != "" {
		before, err = o.resolveIssue(ctx, iss.ProjectID, beforeRef)
	} else {
		after, err = o.resolveIssue(ctx, iss.ProjectID, afterRef)
	}
	if err != nil {
		return false, "", err
	}
	if at > 0 {
		was = refs[at-1].Identifier
	}
	if after != nil && at > 0 && refs[at-1].ID == after.ID || before != nil && at >= 0 && at+1 < len(refs) && refs[at+1].ID == before.ID {
		return false, was, nil // it stands there already
	}
	rank, err := o.issueRank(ctx, iss.ProjectID, iss.ID, iss.Status, before, after)
	if err != nil {
		return false, "", err
	}
	iss.SortOrder = rank
	return true, was, nil
}

// --- comment_issue ---------------------------------------------------------------

type commentIssueInput struct {
	ProjectID string `json:"project_id"`
	Issue     string `json:"issue"`
	Comment   string `json:"comment"`
}

func (in commentIssueInput) reach(ctx context.Context, o *Orchestrator, iss *model.Issue) (string, error) {
	return o.issueReach(ctx, iss, false)
}

func (in commentIssueInput) names() (fields, refs []string) { return nil, nil }

func planCommentIssue(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in commentIssueInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	iss, err := p.changeIssue(ctx, o, in.ProjectID, in.Issue)
	if err != nil {
		return plan, err
	}
	if err := noThreadLink(in.Comment); err != nil {
		return plan, err
	}
	in.ProjectID, in.Issue = iss.ProjectID, iss.Identifier
	if in.Comment, err = o.commentBody(ctx, iss.ProjectID, inertMarkdown(in.Comment)); err != nil {
		return plan, err
	}
	tracker, err := in.reach(ctx, o, iss)
	if err != nil {
		return plan, err
	}
	plan = actionPlan{project: iss.ProjectID, target: iss.ID, title: iss.Identifier, input: in, asks: asksFor(tracker)}
	plan.run = func(ctx context.Context, id string) (string, error) {
		return o.changeIssueAs(ctx, p, id, iss.ID, tracker, in, func(cur *model.Issue, now time.Time) (issueEdit, error) {
			return issueEdit{IssueChange: store.IssueChange{Comments: []model.IssueComment{platformComment(cur, in.Comment, now)}}}, nil
		})
	}
	return plan, nil
}

func platformComment(iss *model.Issue, body string, at time.Time) model.IssueComment {
	return model.IssueComment{IssueID: iss.ID, Source: model.CommentSourcePlatform, Body: body, CreatedAt: at}
}

// --- triage_issue ----------------------------------------------------------------

const (
	decisionAccept  = "accept"
	decisionDismiss = "dismiss"
	decisionMerge   = "merge"
)

type triageIssueInput struct {
	ProjectID string `json:"project_id"`
	Issue     string `json:"issue"`
	Decision  string `json:"decision"`
	To        string `json:"to,omitempty"`
	Into      string `json:"into,omitempty"`
}

func (in triageIssueInput) reach(ctx context.Context, o *Orchestrator, iss *model.Issue) (string, error) {
	tracker, err := o.issueReach(ctx, iss, in.Decision == decisionAccept)
	if err != nil || tracker != "" || in.Decision != decisionMerge {
		return tracker, err
	}
	into, err := o.resolveIssue(ctx, iss.ProjectID, in.Into)
	if err != nil {
		return "", err
	}
	return o.issueReach(ctx, into, false)
}

func (in triageIssueInput) names() (fields, refs []string) { return nil, givenRefs(in.Into) }

// planTriageIssue is the accept and dismiss a person has in the triage
// inbox (leaveParked), and the merge only an agent has.
func planTriageIssue(ctx context.Context, o *Orchestrator, p *actionPerson, input json.RawMessage) (actionPlan, error) {
	var plan actionPlan
	var in triageIssueInput
	if err := decodeAction(input, &in); err != nil {
		return plan, err
	}
	iss, err := p.changeIssue(ctx, o, in.ProjectID, in.Issue)
	if err != nil {
		return plan, err
	}
	in.ProjectID, in.Issue = iss.ProjectID, iss.Identifier
	if in.Decision == decisionAccept && in.To == "" {
		in.To = string(model.IssueBacklog)
	}
	switch {
	case !slices.Contains([]string{decisionAccept, decisionDismiss, decisionMerge}, in.Decision):
		return plan, fmt.Errorf("%w: decision must be accept, dismiss or merge", ErrInvalid)
	case in.Decision != decisionAccept && in.To != "":
		return plan, fmt.Errorf("%w: only accept takes to", ErrInvalid)
	case in.Decision == decisionAccept && in.To != string(model.IssueBacklog) && in.To != string(model.IssueTodo):
		return plan, fmt.Errorf("%w: accept moves an issue to backlog or todo", ErrInvalid)
	case (in.Decision == decisionMerge) != (in.Into != ""):
		return plan, fmt.Errorf("%w: merge, and only merge, names the issue that stays in into", ErrInvalid)
	}
	if in.Into != "" {
		into, err := o.resolveIssue(ctx, iss.ProjectID, in.Into)
		if err != nil {
			return plan, err
		}
		in.Into = into.Identifier
	}
	plan.project, plan.target, plan.title, plan.input = iss.ProjectID, iss.ID, iss.Identifier, in
	if _, err := o.triageChange(ctx, in, iss, time.Now()); err != nil {
		return plan, err
	}
	tracker, err := in.reach(ctx, o, iss)
	if err != nil {
		return plan, err
	}
	plan.asks = asksFor(tracker)
	plan.run = func(ctx context.Context, id string) (string, error) {
		return o.changeIssueAs(ctx, p, id, iss.ID, tracker, in, func(cur *model.Issue, now time.Time) (issueEdit, error) {
			return o.triageChange(ctx, in, cur, now)
		})
	}
	return plan, nil
}

// triageChange works out a triage decision about cur.
func (o *Orchestrator) triageChange(ctx context.Context, in triageIssueInput, cur *model.Issue, now time.Time) (issueEdit, error) {
	var c issueEdit
	if !cur.Status.Parked() {
		return c, conflict("issue %s is %s, not in triage or deferred", cur.Identifier, cur.Status)
	}
	typ, to, decision := "issue.dismissed", model.IssueCancelled, map[string]any{}
	switch in.Decision {
	case decisionAccept:
		typ, to = "issue.accepted", model.IssueStatus(in.To)
		c.export, c.release = true, model.IssueTrackedFields
	case decisionMerge:
		into, err := o.resolveIssue(ctx, cur.ProjectID, in.Into)
		if err != nil {
			return c, err
		}
		if err := o.checkMerge(ctx, cur, into); err != nil {
			return c, err
		}
		decision["into"], decision["into_id"] = into.Identifier, into.ID
		c.Comments = []model.IssueComment{platformComment(into, mergedText(cur), now), platformComment(cur, mergedPointer(into), now)}
	}
	next := *cur
	setIssueStatus(&next, to, now)
	next.UpdatedAt = now
	decision["to"] = to
	c.Issues, c.Was = []model.Issue{next}, 1
	c.Events = []model.TimelineEvent{
		{IssueID: cur.ID, Type: typ, CreatedAt: now, Payload: decision},
		{IssueID: cur.ID, Type: "issue.status", CreatedAt: now, Payload: map[string]any{"from": cur.Status, "to": to}},
	}
	return c, nil
}

// checkMerge refuses a merge that would lose something. The duplicate stays,
// closed, with its text, comments and tasks; what closing it would cut loose
// are open sub-issues and the issues that wait for it.
func (o *Orchestrator) checkMerge(ctx context.Context, from, into *model.Issue) error {
	if into.ID == from.ID {
		return fmt.Errorf("%w: an issue cannot be merged into itself", ErrInvalid)
	}
	if into.Status.Closed() {
		return conflict("%s is %s; merge into an open issue, or dismiss %s", into.Identifier, into.Status, from.Identifier)
	}
	refs, err := o.st.ProjectIssueRefs(ctx, from.ProjectID)
	if err != nil {
		return err
	}
	waiting, err := o.st.IssueBlocking(ctx, from.ID)
	if err != nil {
		return err
	}
	for _, r := range refs {
		switch {
		case r.Status.Closed():
		case r.ParentID == from.ID:
			return conflict("%s has the open sub-issue %s; give that another parent first", from.Identifier, r.Identifier)
		case slices.Contains(waiting, r.ID):
			return conflict("%s is blocked by %s; change that first, for example to %s", r.Identifier, from.Identifier, into.Identifier)
		}
	}
	return nil
}

// mergedText is the comment that brings a duplicate's text to the issue that
// stays. A text too long for a comment is cut: the duplicate still has it.
func mergedText(from *model.Issue) string {
	body := "Merged from " + from.Identifier + ": " + from.Title
	if from.Description != "" {
		body += "\n\n" + from.Description
	}
	if from.Source == model.IssueSourceAgentThread {
		body = inertMarkdown(body)
	}
	return normalizeCommentBody(body)
}

// mergedPointer is the comment that leads from a duplicate to the issue that
// stays, for the tracker's readers too when that issue is there.
func mergedPointer(into *model.Issue) string {
	body := "Merged into " + into.Identifier + "."
	if into.External != nil && into.External.URL != "" {
		body += " " + into.External.URL
	}
	return body
}

// --- what the model is told afterwards --------------------------------------------

// subIssuesOf names the sub-issues of iss in their order.
func (o *Orchestrator) subIssuesOf(ctx context.Context, iss *model.Issue) []string {
	subs, err := o.st.ListIssues(ctx, store.IssueFilter{ProjectID: iss.ProjectID, ParentID: iss.ID})
	if err != nil {
		o.log.Warn("Agent action: list sub-issues", "issue", iss.ID, "err", err)
	}
	var out []string
	for _, sub := range subs {
		out = append(out, sub.Identifier)
	}
	return out
}

// askedOf is what an earlier change to an issue asked for, in short: the
// issue itself says what became of it.
func askedOf(input json.RawMessage) map[string]any {
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return nil
	}
	delete(in, "project_id")
	delete(in, "issue")
	for field, v := range in {
		if text, ok := v.(string); ok {
			in[field] = clipText(text, 120)
		}
	}
	return in
}
