package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/subtasks"
)

// A task that works on an issue with open sub-issues coordinates them: its
// context lists them (renderSubIssuesSection), and its agent starts one
// subtask per sub-issue with an "issue:" line in the block. Such a linked
// subtask differs from an ordinary one:
//
//   - it is filed under the sub-issue, whose status then follows it;
//   - it is refused while the sub-issue is blocked, already worked on, or was
//     tried maxSubIssueAttempts times (checkSubIssue);
//   - its outcome, a failure included, goes to the coordinator without a
//     human sending it (deliverSubIssues), and so does a refused block. Until
//     then the coordinator waits, so it does not show up for review early;
//   - the human's verdict on the whole covers it: marking the coordinator
//     done marks its linked subtasks in review done, and closing the issue
//     closes the sub-issues in review that were done that way.
//
// Only a human starts that chain and only a human ends it.

const (
	// maxSubIssueAttempts bounds the subtasks one coordinator starts for one
	// sub-issue, so a failing one cannot be retried for ever unattended.
	maxSubIssueAttempts = 3
	// maxListedSubIssues bounds the sub-issues a coordinator's context lists.
	maxListedSubIssues = 40
	// subIssueRetryDelay is how long an outcome that could not be delivered
	// (the project is paused, the agent is busy) waits for the next try.
	subIssueRetryDelay = 30 * time.Second
	// subIssueSettleGrace is how long a settled turn, the subtask's and the
	// coordinator's, must have been quiet before an outcome is sent: it covers
	// the tailer reading the final reply and any blocks in it.
	subIssueSettleGrace = 8 * time.Second
	// refusalHeading starts each refused block in a message to a coordinator.
	refusalHeading = "## Subtask not started: "
)

// subIssueRefusal is a linked block that was refused and that its
// coordinator's agent has not been told about.
type subIssueRefusal struct {
	source, key, reason string
}

// subIssuePlan is the state of an issue's sub-issues.
type subIssuePlan struct {
	children []model.Issue
	refs     map[string]store.IssueRefRow
	tasks    map[string][]store.IssueTaskRow
	// linked are the coordinator's linked subtasks, in creation order, and
	// undelivered the ids of those whose outcome its agent does not have.
	linked      []model.Task
	undelivered map[string]bool
}

// subIssuePlan loads the sub-issues of issueID. coordinator is the task that
// runs them, nil while it is being created.
func (o *Orchestrator) subIssuePlan(ctx context.Context, projectID, issueID string, coordinator *model.Task) (*subIssuePlan, error) {
	children, err := o.st.ListIssues(ctx, store.IssueFilter{ProjectID: projectID, ParentID: issueID})
	if err != nil {
		return nil, err
	}
	p := &subIssuePlan{
		children:    children,
		refs:        make(map[string]store.IssueRefRow),
		tasks:       make(map[string][]store.IssueTaskRow),
		undelivered: make(map[string]bool),
	}
	if len(children) == 0 {
		return p, nil
	}
	refs, err := o.st.ProjectIssueRefs(ctx, projectID)
	if err != nil {
		return nil, err
	}
	for _, r := range refs {
		p.refs[r.ID] = r
	}
	rows, err := o.st.IssueTaskRows(ctx, projectID, "")
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		p.tasks[r.IssueID] = append(p.tasks[r.IssueID], r)
	}
	if coordinator != nil {
		if p.linked, err = o.linkedSubtasks(ctx, *coordinator); err != nil {
			return nil, err
		}
		for _, t := range o.undeliveredOutcomes(ctx, p.linked) {
			p.undelivered[t.ID] = true
		}
	}
	return p, nil
}

func (p *subIssuePlan) child(id string) *model.Issue {
	for i := range p.children {
		if p.children[i].ID == id {
			return &p.children[i]
		}
	}
	return nil
}

// running is the live task working on an issue, if any.
func (p *subIssuePlan) running(issueID string) *store.IssueTaskRow {
	for i, r := range p.tasks[issueID] {
		if r.Summary.Status.OpenSubtask() {
			return &p.tasks[issueID][i]
		}
	}
	return nil
}

// stopped reports whether the human stopped the latest subtask of a
// sub-issue, which is not the coordinator's to start again.
func (p *subIssuePlan) stopped(issueID string) bool {
	stopped := false
	for _, t := range p.linked {
		if t.IssueID == issueID {
			stopped = t.Status == model.TaskStopped
		}
	}
	return stopped
}

func (p *subIssuePlan) attempts(issueID string) int {
	n := 0
	for _, t := range p.linked {
		if t.IssueID == issueID {
			n++
		}
	}
	return n
}

// finished reports whether work that waits for issueID may start: the issue
// is closed, or it is a sub-issue of the same parent whose work is in review
// and, when this coordinator ran it, has reached the coordinator. Any other
// blocker is the human's to finish.
func (p *subIssuePlan) finished(issueID string) bool {
	ref, ok := p.refs[issueID]
	if !ok || ref.Status.Closed() {
		return true
	}
	if p.child(issueID) == nil || p.running(issueID) != nil {
		return false
	}
	// The issue follows its tasks a moment later; the tasks are current.
	if ref.Status != model.IssueInReview && followStatus(p.tasks[issueID]) != model.IssueInReview {
		return false
	}
	for _, t := range p.linked {
		if t.IssueID == issueID && p.undelivered[t.ID] {
			return false
		}
	}
	return true
}

// blockers are the identifiers of the unfinished issues that block iss.
func (p *subIssuePlan) blockers(iss model.Issue) []string {
	var out []string
	for _, id := range iss.BlockedBy {
		if !p.finished(id) {
			out = append(out, p.refs[id].Identifier)
		}
	}
	return out
}

// open are the sub-issues still to be worked on: not closed, not parked
// (triage and deferred wait for the human) and not finished.
func (p *subIssuePlan) open() []model.Issue {
	var out []model.Issue
	for _, iss := range p.children {
		if iss.Status.Parked() || p.finished(iss.ID) {
			continue
		}
		out = append(out, iss)
	}
	return out
}

// state says in a few words what a coordinator can do with an open sub-issue.
func (p *subIssuePlan) state(iss model.Issue) string {
	if r := p.running(iss.ID); r != nil {
		return "being worked on by task " + r.Summary.ID
	}
	for _, t := range p.linked {
		if t.IssueID == iss.ID && p.undelivered[t.ID] {
			return "finished, outcome on its way to you"
		}
	}
	if p.stopped(iss.ID) {
		return "stopped by the human; leave it to them"
	}
	if blockers := p.blockers(iss); len(blockers) > 0 {
		return "blocked by " + strings.Join(blockers, ", ")
	}
	if n := p.attempts(iss.ID); n >= maxSubIssueAttempts {
		return fmt.Sprintf("tried %d times, the limit; leave it to the human", n)
	} else if n > 0 {
		return fmt.Sprintf("can start again, tried %d of %d times", n, maxSubIssueAttempts)
	}
	return "can start now"
}

// inheritsIssue reports a subtask that has its delegating task's issue: it
// does a part of that work and does not coordinate the sub-issues itself.
func (o *Orchestrator) inheritsIssue(ctx context.Context, subtaskKey, parentID, issueID string) bool {
	if strings.TrimSpace(subtaskKey) == "" || strings.TrimSpace(parentID) == "" {
		return false
	}
	parent, err := o.st.GetTask(ctx, strings.TrimSpace(parentID))
	return err == nil && parent != nil && parent.IssueID == issueID
}

// renderSubIssuesSection is the "## Sub-issues" block of a coordinator's
// context: which sub-issues are open and how to run each in a subtask. Empty
// when there is nothing to coordinate.
func (o *Orchestrator) renderSubIssuesSection(ctx context.Context, in CreateTaskInput, kind string) (string, error) {
	if in.IssueID == "" || in.noSubIssues ||
		o.inheritsIssue(ctx, in.SubtaskKey, in.ParentID, in.IssueID) {
		return "", nil
	}
	parent, err := o.st.GetIssue(ctx, in.IssueID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return "", nil
		}
		return "", err
	}
	plan, err := o.subIssuePlan(ctx, in.ProjectID, in.IssueID, nil)
	if err != nil {
		return "", err
	}
	open := plan.open()
	if len(open) == 0 {
		return "", nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## Sub-issues\nThis task coordinates %s: do its open sub-issues through subtasks, one per\n", parent.Identifier)
	b.WriteString("sub-issue, without asking the human first. As this task was created they were:\n")
	for i, iss := range open {
		if i == maxListedSubIssues {
			fmt.Fprintf(&b, "\n- …and %d more: GET /api/issues/%s lists them.", len(open)-i, parent.Identifier)
			break
		}
		fmt.Fprintf(&b, "\n- %s %q (%s): %s", iss.Identifier, oneLineClip(iss.Title, 100), iss.Status, plan.state(iss))
	}
	agent := "<your agent kind>"
	if kind != "" {
		agent = kind
	}
	b.WriteString("\n\n")
	b.WriteString(skillText(
		"End your reply with one block (four backticks) for every sub-issue that can start",
		"now, all in the same reply:",
		"",
		subtasks.Fence,
		"agent: "+agent,
		"key: <short slug>",
		"issue: <the sub-issue's identifier>",
		"---",
		"<the complete brief: read the sub-issue first (GET /api/issues/<identifier>)>",
		subtasks.Closing,
		"",
		"- Delta Agent files the subtask under its sub-issue and moves that issue's status;",
		"  do not change it yourself. It refuses a sub-issue that is still blocked, so",
		"  leave blocked ones for a later reply and do not use after: here.",
		"- Then end your turn; do not wait or poll. Unlike other subtasks, these send their",
		"  \"Subtask outcome: <key>\" to you by themselves, with what can start next.",
		"- A subtask in its own worktree starts from your branch's last commit. Commit what",
		"  it needs before you start it, and merge each finished subtask's branch into",
		"  yours before you start what it was blocking.",
		fmt.Sprintf("- Start a failed sub-issue again under a new key, at most %d times in all. One the", maxSubIssueAttempts),
		"  human stopped, or one blocked by an issue outside this list, is the human's:",
		"  go on with the rest and name it in your reply.",
		"- When none is left to start, finish what the parent issue itself still asks,",
		"  verify the whole, and give the result per sub-issue in your final reply.",
	))
	return b.String(), nil
}

// linkedSubtasks are the subtasks of parent that work on sub-issues of its
// issue, in creation order.
func (o *Orchestrator) linkedSubtasks(ctx context.Context, parent model.Task) ([]model.Task, error) {
	if parent.IssueID == "" {
		return nil, nil
	}
	family, err := o.st.ListSubtasks(ctx, parent.ID)
	if err != nil {
		return nil, err
	}
	var out []model.Task
	under := make(map[string]bool)
	for _, t := range family {
		if t.IssueID == "" || t.IssueID == parent.IssueID {
			continue
		}
		is, known := under[t.IssueID]
		if !known {
			iss, err := o.st.GetIssue(ctx, t.IssueID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return nil, err
			}
			is = err == nil && iss.ParentID == parent.IssueID
			under[t.IssueID] = is
		}
		if is {
			out = append(out, t)
		}
	}
	return out, nil
}

// subIssueRefs are the sub-issues that linked ones among children work on,
// keyed by task.
func (o *Orchestrator) subIssueRefs(ctx context.Context, parentID string, children []model.Task) map[string]*model.IssueRef {
	filed := false
	for _, t := range children {
		filed = filed || t.IssueID != ""
	}
	if !filed {
		return nil
	}
	parent, err := o.st.GetTask(ctx, parentID)
	if err != nil || parent == nil {
		return nil
	}
	out := make(map[string]*model.IssueRef)
	for _, t := range children {
		if t.IssueID == "" || t.IssueID == parent.IssueID || parent.IssueID == "" {
			continue
		}
		iss, err := o.st.GetIssue(ctx, t.IssueID)
		if err != nil || iss.ParentID != parent.IssueID {
			continue
		}
		out[t.ID] = &model.IssueRef{
			ID: iss.ID, Identifier: iss.Identifier, Title: iss.Title, Status: iss.Status, Priority: iss.Priority,
		}
	}
	return out
}

// coordinatorOf is the task whose linked subtask t is, or nil.
func (o *Orchestrator) coordinatorOf(ctx context.Context, t model.Task) *model.Task {
	if t.SubtaskKey == "" || t.ParentID == "" || t.IssueID == "" {
		return nil
	}
	parent, err := o.st.GetTask(ctx, t.ParentID)
	if err != nil || parent == nil || parent.IssueID == "" || parent.IssueID == t.IssueID {
		return nil
	}
	iss, err := o.st.GetIssue(ctx, t.IssueID)
	if err != nil || iss.ParentID != parent.IssueID {
		return nil
	}
	return parent
}

// undeliveredOutcomes are the linked subtasks that have settled or ended and
// whose outcome the coordinator does not have: never sent, or sent before
// their latest run started.
func (o *Orchestrator) undeliveredOutcomes(ctx context.Context, linked []model.Task) []model.Task {
	if len(linked) == 0 {
		return nil
	}
	handed := o.handedBackAt(ctx, linked)
	var out []model.Task
	for _, t := range linked {
		if t.Status.OpenSubtask() {
			continue
		}
		at, sent := handed[t.ID]
		o.subtaskWaitMu.Lock()
		if told, ok := o.subIssueTold[t.ID]; ok && told.After(at) {
			at, sent = told, true
		}
		o.subtaskWaitMu.Unlock()
		if sent {
			run, err := o.st.LatestRun(ctx, t.ID)
			if err != nil || run == nil || !run.StartedAt.After(at) {
				continue
			}
		}
		out = append(out, t)
	}
	return out
}

// subIssueNews counts what a coordinator's agent still has to be told:
// outcomes of linked subtasks and refused blocks. A read error counts as
// none, as in subtasksOpen.
func (o *Orchestrator) subIssueNews(ctx context.Context, taskID string) int {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil || task == nil || task.IssueID == "" {
		return 0
	}
	linked, err := o.linkedSubtasks(ctx, *task)
	if err != nil {
		o.log.Debug("sub-issues: list subtasks", "task", taskID, "err", err)
		return 0
	}
	return len(o.undeliveredOutcomes(ctx, linked)) + len(o.pendingRefusals(taskID))
}

func (o *Orchestrator) pendingRefusals(taskID string) []subIssueRefusal {
	o.subtaskWaitMu.Lock()
	defer o.subtaskWaitMu.Unlock()
	return append([]subIssueRefusal(nil), o.subIssueRefusals[taskID]...)
}

func (o *Orchestrator) addRefusal(taskID string, r subIssueRefusal) {
	o.subtaskWaitMu.Lock()
	defer o.subtaskWaitMu.Unlock()
	for _, have := range o.subIssueRefusals[taskID] {
		if have.source == r.source && have.key == r.key {
			return
		}
	}
	if o.subIssueRefusals == nil {
		o.subIssueRefusals = make(map[string][]subIssueRefusal)
	}
	o.subIssueRefusals[taskID] = append(o.subIssueRefusals[taskID], r)
}

// dropRefusals forgets the first n refusals of a task: its agent has them.
func (o *Orchestrator) dropRefusals(taskID string, n int) {
	o.subtaskWaitMu.Lock()
	defer o.subtaskWaitMu.Unlock()
	rest := o.subIssueRefusals[taskID]
	if rest = rest[min(n, len(rest)):]; len(rest) == 0 {
		delete(o.subIssueRefusals, taskID)
		return
	}
	o.subIssueRefusals[taskID] = append([]subIssueRefusal(nil), rest...)
}

// --- capture --------------------------------------------------------------------

// linkedBlocks is what became of the linked blocks one task's agent wrote. A
// restart reads the conversation again: a block handled then must neither
// start late (its blocker has finished meanwhile) nor be answered twice.
type linkedBlocks struct {
	source  string
	created map[string]bool
	refused map[string]string // key to a reason its agent was not told yet, "" when it was
}

// linkedBlocks reads the record of the message source from the timeline.
func (o *Orchestrator) linkedBlocks(ctx context.Context, taskID, source, content string) (*linkedBlocks, error) {
	if source == "" {
		h := fnv.New64a()
		_, _ = h.Write([]byte(content))
		source = "text:" + strconv.FormatUint(h.Sum64(), 16)
	}
	seen := &linkedBlocks{source: source, created: map[string]bool{}, refused: map[string]string{}}
	evs, err := o.st.ListEvents(ctx, taskID, 0)
	if err != nil {
		return nil, err
	}
	for _, ev := range evs {
		if ev.Type == "subtask.refusals_sent" {
			for key := range seen.refused {
				seen.refused[key] = ""
			}
			continue
		}
		if from, _ := ev.Payload["source"].(string); from != source {
			continue
		}
		key, _ := ev.Payload["key"].(string)
		switch ev.Type {
		case "subtask.created":
			seen.created[key] = true
		case "subtask.refused":
			seen.refused[key], _ = ev.Payload["error"].(string)
		}
	}
	return seen, nil
}

// refuseSubIssue records a linked block that was not started, for the human
// on the timeline and for the coordinator's agent in its next message.
func (o *Orchestrator) refuseSubIssue(ctx context.Context, taskID, runID, source string, p subtasks.Proposal, reason error) {
	o.timeline(ctx, taskID, runID, "subtask.refused", map[string]any{
		"reason": "sub_issue", "source": source, "key": p.Key, "issue": p.Issue, "error": reason.Error(),
	})
	o.addRefusal(taskID, subIssueRefusal{source: source, key: p.Key, reason: reason.Error()})
	o.noteSubtaskParent(taskID)
}

// checkSubIssue resolves the issue a block names and refuses one parent
// cannot start a subtask for now.
func (o *Orchestrator) checkSubIssue(ctx context.Context, parent model.Task, p subtasks.Proposal, keyUsed bool) (*model.Issue, error) {
	if parent.IssueID == "" {
		return nil, fmt.Errorf("issue: %s needs a task that works on its parent issue, and this task has no issue", p.Issue)
	}
	if !o.moduleOn(ctx, parent.ProjectID, modules.Issues) {
		return nil, errors.New("the Issues module is off in this project")
	}
	if parent.BakeOffID != "" {
		return nil, errors.New("a bake-off contender does the whole issue itself")
	}
	if o.inheritsIssue(ctx, parent.SubtaskKey, parent.ParentID, parent.IssueID) {
		return nil, errors.New("the task that delegated this one coordinates the sub-issues")
	}
	iss, err := o.resolveIssue(ctx, parent.ProjectID, p.Issue)
	if err != nil {
		return nil, err
	}
	plan, err := o.subIssuePlan(ctx, parent.ProjectID, parent.IssueID, &parent)
	if err != nil {
		return nil, err
	}
	switch {
	case plan.child(iss.ID) == nil:
		return nil, fmt.Errorf("%s is not a sub-issue of this task's issue", iss.Identifier)
	case iss.Status.Closed():
		return nil, fmt.Errorf("%s is already %s", iss.Identifier, iss.Status)
	case iss.Status.Parked():
		return nil, fmt.Errorf("%s is %s, which only the human moves on", iss.Identifier, iss.Status)
	case keyUsed:
		return nil, fmt.Errorf("key %q was used before; give the block a new key", p.Key)
	case p.After != "":
		return nil, errors.New("leave out after: with issue:; start the subtask once the other one's outcome has arrived")
	}
	if r := plan.running(iss.ID); r != nil {
		return nil, fmt.Errorf("task %s is already working on %s", r.Summary.ID, iss.Identifier)
	}
	if plan.stopped(iss.ID) {
		return nil, fmt.Errorf("the human stopped the subtask for %s; leave it to them", iss.Identifier)
	}
	if blockers := plan.blockers(*iss); len(blockers) > 0 {
		return nil, fmt.Errorf("%s is still blocked by %s", iss.Identifier, strings.Join(blockers, ", "))
	}
	if plan.attempts(iss.ID) >= maxSubIssueAttempts {
		return nil, fmt.Errorf("%s was tried %d times, the limit; leave it to the human", iss.Identifier, maxSubIssueAttempts)
	}
	return iss, nil
}

// --- delivery -------------------------------------------------------------------

var msgOutcomeDelivered = i18n.Define("server.status.outcomeDelivered",
	`Outcome sent to the parent task "{title}" automatically: this subtask works on one of its sub-issues.`,
	"Status line in a subtask's conversation. {title} is the task that delegated it.")

// deliverSubIssues sends a coordinator's idle agent the outcomes of its
// linked subtasks and the blocks that were refused, in one message. What it
// cannot send now it tries again later: a settled turn and a changed subtask
// both come back here, and a timer covers a pause.
func (o *Orchestrator) deliverSubIssues(ctx context.Context, parentID string) {
	if !o.settledLive(parentID) {
		return
	}
	parent, err := o.st.GetTask(ctx, parentID)
	if err != nil || parent == nil || parent.IssueID == "" {
		return
	}
	// A human may be sending the same outcome.
	o.handbackMu.Lock()
	defer o.handbackMu.Unlock()
	linked, err := o.linkedSubtasks(ctx, *parent)
	if err != nil {
		o.log.Warn("sub-issues: list subtasks", "task", parentID, "err", err)
		return
	}
	subs, settling := o.readyOutcomes(o.undeliveredOutcomes(ctx, linked))
	refusals := o.pendingRefusals(parentID)
	if len(subs) == 0 && len(refusals) == 0 && !settling {
		return
	}
	quiet, parentSettling := o.quietTurn(*parent)
	if settling || parentSettling {
		o.retrySubIssues(parentID, o.subIssueGrace)
		return
	}
	if !quiet || o.maskBlocked(ctx, parent.ProjectID) {
		// At a dialog, or its replies cannot be read while the secrets key is
		// locked.
		o.retrySubIssues(parentID, subIssueRetryDelay)
		return
	}
	left := len(subs)
	subs = subs[:min(len(subs), maxHandbackSubtasks)]
	if o.pausedFor(parent.ProjectID) != nil {
		o.retrySubIssues(parentID, subIssueRetryDelay)
		return
	}
	if err := o.parentAcceptsHandback(ctx, *parent); err != nil {
		o.log.Debug("sub-issues: agent not ready", "task", parentID, "err", err)
		o.retrySubIssues(parentID, subIssueRetryDelay)
		return
	}
	text, refs := o.composeSubIssueNews(ctx, *parent, subs, refusals)
	for len(text) > maxHandbackBytes && len(subs) > 1 {
		subs = subs[:len(subs)-1]
		text, refs = o.composeSubIssueNews(ctx, *parent, subs, refusals)
	}
	artifactIDs := make([]string, 0, len(refs))
	for _, ref := range refs {
		artifactIDs = append(artifactIDs, ref.ID)
	}
	// Not a person's reply: it gives a task at its spend limit no new one.
	seq, err := o.sendMessage(ctx, parentID, text, artifactIDs, nil, false, false)
	if err != nil {
		o.log.Info("sub-issues: deliver outcome", "task", parentID, "err", err)
		o.retrySubIssues(parentID, subIssueRetryDelay)
		return
	}
	runID := o.latestRunID(ctx, parentID)
	if len(refusals) > 0 {
		o.dropRefusals(parentID, len(refusals))
		o.timeline(ctx, parentID, runID, "subtask.refusals_sent", map[string]any{"count": len(refusals), "seq": seq})
	}
	if len(subs) > 0 {
		o.recordHandback(ctx, *parent, runID, subs, msgOutcomeDelivered, map[string]any{
			"seq": seq, "artifacts": artifactIDs, "automatic": true,
		})
	}
	if left > len(subs) {
		o.retrySubIssues(parentID, subIssueRetryDelay)
	}
	o.publish(events.TaskUpdated, parentID, runID, 0)
}

// recordHandback marks subs as handed back to parent and says so on both
// sides. extra goes on both timelines.
func (o *Orchestrator) recordHandback(ctx context.Context, parent model.Task, parentRunID string, subs []model.Task, line i18n.Message, extra map[string]any) {
	ids := make([]string, 0, len(subs))
	for _, t := range subs {
		ids = append(ids, t.ID)
	}
	now := time.Now().UTC()
	if err := o.st.MarkHandedBack(ctx, ids, now); err != nil {
		// The parent has the message; only the "sent" marker is missing.
		o.log.Warn("handback: record", "task", parent.ID, "err", err)
		// Remembered here, so an automatic delivery does not repeat itself.
		o.subtaskWaitMu.Lock()
		if o.subIssueTold == nil {
			o.subIssueTold = make(map[string]time.Time)
		}
		for _, id := range ids {
			o.subIssueTold[id] = now
		}
		o.subtaskWaitMu.Unlock()
	}
	event := map[string]any{"subtasks": ids, "keys": subtaskKeys(subs)}
	for k, v := range extra {
		event[k] = v
	}
	o.timeline(ctx, parent.ID, parentRunID, "subtask.handed_back", event)
	for _, t := range subs {
		runID := o.latestRunID(ctx, t.ID)
		if runID != "" {
			o.appendRunStatus(ctx, t.ID, runID, line, i18n.Args{"title": parent.Title})
		}
		event := map[string]any{"parent": parent.ID}
		for _, k := range []string{"seq", "resend", "automatic"} {
			if v, ok := extra[k]; ok {
				event[k] = v
			}
		}
		o.timeline(ctx, t.ID, runID, "subtask.handed_back", event)
		o.publish(events.TaskUpdated, t.ID, runID, 0)
	}
}

// settledLive reports a task whose live agent has ended its turn.
func (o *Orchestrator) settledLive(taskID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	return ok && !ar.ended && ar.task.Status.Settled()
}

// quietTurn reports how a task's turn stands for an outcome: ready when it has
// ended and been quiet for the grace, or when no agent is live any more;
// otherwise settling says that only the grace is missing.
func (o *Orchestrator) quietTurn(t model.Task) (ready, settling bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	since := t.UpdatedAt
	if ar, ok := o.active[t.ID]; ok && !ar.ended {
		if !ar.task.Status.Settled() || ar.initialPrompt != "" || ar.initialDelivering ||
			ar.answering || ar.recoveringTurn != 0 || ar.dialog != nil || ar.unreported {
			return false, false
		}
		since = ar.task.UpdatedAt
		if ar.run.LastActivityAt.After(since) {
			since = ar.run.LastActivityAt
		}
	}
	if time.Since(since) < o.subIssueGrace {
		return false, true
	}
	return true, false
}

// readyOutcomes picks the outcomes to send now. settling says that one more
// is about to be complete, so one message can carry them together. A subtask
// that hit its plan's usage limit is not finished: it goes on once the human
// switches it or the limit resets, and the coordinator waits for that.
func (o *Orchestrator) readyOutcomes(subs []model.Task) (ready []model.Task, settling bool) {
	for _, t := range subs {
		if t.UsageLimited && t.Status != model.TaskStopped {
			continue
		}
		ok, soon := o.quietTurn(t)
		settling = settling || soon
		if ok {
			ready = append(ready, t)
		}
	}
	return ready, settling
}

// retrySubIssues looks at a coordinator again after delay.
func (o *Orchestrator) retrySubIssues(parentID string, delay time.Duration) {
	o.subtaskWaitMu.Lock()
	defer o.subtaskWaitMu.Unlock()
	if o.subIssueRetry[parentID] {
		return
	}
	if o.subIssueRetry == nil {
		o.subIssueRetry = make(map[string]bool)
	}
	o.subIssueRetry[parentID] = true
	time.AfterFunc(delay, func() {
		o.subtaskWaitMu.Lock()
		delete(o.subIssueRetry, parentID)
		o.subtaskWaitMu.Unlock()
		if o.schedCtx.Err() == nil {
			o.noteSubtaskParent(parentID)
		}
	})
}

// composeSubIssueNews is the message a coordinator receives: the outcomes,
// the refused blocks, and where every open sub-issue stands after them.
func (o *Orchestrator) composeSubIssueNews(ctx context.Context, parent model.Task, subs []model.Task, refusals []subIssueRefusal) (string, []model.ArtifactRef) {
	var parts []string
	var refs []model.ArtifactRef
	if len(subs) > 0 {
		var text string
		text, refs = o.composeHandback(ctx, subs)
		parts = append(parts, text)
	}
	for _, r := range refusals {
		parts = append(parts, refusalHeading+r.key+"\n"+strings.TrimSuffix(r.reason, ".")+".")
	}
	plan, err := o.subIssuePlan(ctx, parent.ProjectID, parent.IssueID, &parent)
	if err != nil {
		o.log.Debug("sub-issues: plan", "task", parent.ID, "err", err)
		return strings.Join(parts, "\n\n"), refs
	}
	var b strings.Builder
	b.WriteString("## Sub-issues now\nSent by Delta Agent, not by the human.")
	for _, t := range subs {
		delete(plan.undelivered, t.ID)
	}
	open := plan.open()
	if len(open) == 0 {
		b.WriteString(" Every sub-issue is finished: merge what is not in your branch yet, finish the parent issue, verify the whole and report.")
	} else {
		b.WriteString(" Merge the finished work into your branch before you start what it was blocking.\n")
	}
	for i, iss := range open {
		if i == maxListedSubIssues {
			fmt.Fprintf(&b, "\n- …and %d more", len(open)-i)
			break
		}
		fmt.Fprintf(&b, "\n- %s %q: %s", iss.Identifier, oneLineClip(iss.Title, 100), plan.state(iss))
	}
	return strings.Join(append(parts, b.String()), "\n\n"), refs
}

// --- the human's verdict --------------------------------------------------------

// completeSubIssueTasks marks the linked subtasks of a task the human marked
// done as done too: the coordinator's result, which the human accepted,
// contains theirs. One whose definition of done is not confirmed stays in
// review. It reports whether any was marked.
func (o *Orchestrator) completeSubIssueTasks(ctx context.Context, parent model.Task) bool {
	linked, err := o.linkedSubtasks(ctx, parent)
	if err != nil {
		o.log.Warn("sub-issues: list subtasks", "task", parent.ID, "err", err)
		return false
	}
	marked := false
	for _, t := range linked {
		if t.Status != model.TaskReview {
			continue
		}
		if _, err := o.MarkDoneWithOptions(ctx, t.ID, MarkDoneOptions{
			event: map[string]any{"with_parent": parent.ID},
		}); err != nil {
			o.log.Info("sub-issues: mark subtask done", "task", t.ID, "err", err)
			continue
		}
		marked = true
	}
	return marked
}

// closeSubIssues closes, after the human set an issue to done, its sub-issues
// in review whose work the issue's own task ran in a subtask. A sub-issue
// done any other way keeps its own verdict.
func (o *Orchestrator) closeSubIssues(ctx context.Context, c Caller, projectID, issueID string) {
	children, err := o.st.ListIssues(ctx, store.IssueFilter{
		ProjectID: projectID, ParentID: issueID, Statuses: []model.IssueStatus{model.IssueInReview},
	})
	if err != nil {
		o.log.Warn("sub-issues: list", "issue", issueID, "err", err)
		return
	}
	done := model.IssueDone
	for _, child := range children {
		rows, err := o.st.IssueTaskRows(ctx, "", child.ID)
		if err != nil {
			o.log.Warn("sub-issues: tasks", "issue", child.ID, "err", err)
			continue
		}
		for _, r := range rows {
			if r.Summary.Status != model.TaskReview && r.Summary.Status != model.TaskDone {
				continue
			}
			t, err := o.st.GetTask(ctx, r.Summary.ID)
			if err != nil || t == nil || o.coordinatorOf(ctx, *t) == nil {
				continue
			}
			if _, err := o.UpdateIssueAs(ctx, c, "", child.ID, IssueInput{Status: &done}); err != nil {
				o.log.Warn("sub-issues: close", "issue", child.ID, "err", err)
			}
			break
		}
	}
}
