package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// A handback is a human sending a finished subtask's outcome to the agent of
// the task that delegated it. Delta Agent does so by itself only for a subtask
// that works on a sub-issue of the parent's issue (deliverSubIssues);
// reportSubtaskStatus only posts status lines for the human.

const (
	// HandbackHeading starts every section of a handback message. The
	// subtask protocol promises the parent agent this heading, and the web UI
	// recognises a handback in the parent conversation by it.
	HandbackHeading = "## Subtask outcome: "
	// maxHandbackReplyBytes caps the subtask's final reply in one section.
	maxHandbackReplyBytes = 8 * 1024
	// handbackReplyTruncated ends a reply cut at the cap.
	handbackReplyTruncated = "\n\n[reply truncated at 8 KiB; the full reply is in the subtask's conversation]"
	// maxHandbackBytes caps the whole message the parent receives, edited or
	// composed.
	maxHandbackBytes = 64 * 1024
	// maxHandbackSubtasks caps the subtasks one message carries, so their
	// replies fit maxHandbackBytes. A larger family goes back in several.
	maxHandbackSubtasks = 8
	// maxHandbackFiles bounds the changed-files list of one section.
	maxHandbackFiles = 20
	// handbackDiffTimeout bounds the git work behind one changed-files summary.
	handbackDiffTimeout = 10 * time.Second
)

// Handback refusals. Each is also an ErrConflict, so callers that only know
// the generic sentinel still see a 409.
var (
	// ErrParentBusy: the parent's agent is mid-turn, at a dialog, or not up
	// yet. Try again when it settles.
	ErrParentBusy = errors.New("parent_busy")
	// ErrParentNotLive: the parent has no live agent (stopped, done, failed).
	// A follow-up of the parent is the way to carry the outcome on.
	ErrParentNotLive = errors.New("parent_not_live")
	// ErrAlreadyHandedBack: an outcome was sent before; sending again needs
	// resend: true.
	ErrAlreadyHandedBack = errors.New("already_handed_back")
)

type handbackError struct {
	kind error
	msg  string
}

func (e *handbackError) Error() string { return e.msg }

func (e *handbackError) Is(target error) bool { return target == e.kind || target == ErrConflict }

// HandbackPreview is the composed outcome of one or more subtasks, as the
// parent's agent would receive it.
type HandbackPreview struct {
	ParentID     string           `json:"parent_id"`
	ParentTitle  string           `json:"parent_title"`
	ParentStatus model.TaskStatus `json:"parent_status"`
	// ParentLive reports that the parent has a live agent right now. Without
	// one a send is refused with parent_not_live.
	ParentLive bool `json:"parent_live"`
	// Text is the message: one "## Subtask outcome: <key>" section per
	// subtask, in the requested order.
	Text     string                 `json:"text"`
	Subtasks []model.SubtaskSummary `json:"subtasks"`
	// Artifacts are passed with the message as referenced artifacts, at most
	// maxArtifactRefs, newest first per subtask.
	Artifacts []model.ArtifactRef `json:"artifacts"`
	// Ready are the parent's other finished subtasks whose outcome has not
	// been sent, in delegation order: the ones this message could carry too.
	Ready []model.SubtaskSummary `json:"ready"`
	// OpenSubtasks counts the parent's subtasks still queued or under way,
	// whose outcomes a later message would carry.
	OpenSubtasks int `json:"open_subtasks"`
	// ParentAgent is what waking the parent's live agent costs; nil without
	// one.
	ParentAgent *HandbackParentAgent `json:"parent_agent,omitempty"`
}

// HandbackParentAgent tells the human what a handback wakes: every message
// starts a turn that sends the parent's whole context again, read from the
// provider's prompt cache while it is warm and written to it again, at a
// premium, once the agent has been idle longer than the cache keeps it.
type HandbackParentAgent struct {
	// IdleSince is when the agent's last model call was recorded, or, when
	// its transcript gives no call times, when its run was last active.
	IdleSince *time.Time `json:"idle_since,omitempty"`
	// ContextTokens is the prompt of that call: about what the handback's
	// turn sends again. Zero (omitted) when the transcript does not say.
	ContextTokens int64 `json:"context_tokens,omitempty"`
	// CacheTTLSeconds is how long the provider keeps the prompt cached after
	// a call. Zero (omitted) when unknown.
	CacheTTLSeconds int64 `json:"cache_ttl_seconds,omitempty"`
}

// HandbackInput is a send request. Text empty sends the composed outcome.
type HandbackInput struct {
	SubtaskIDs []string `json:"subtask_ids"`
	Text       string   `json:"text"`
	// MarkDone also marks each subtask done after the message is delivered.
	MarkDone bool `json:"mark_done"`
	// Resend confirms sending an outcome that was already handed back.
	Resend bool `json:"resend"`
	// agent: an agent of Agent mode sends it (hand_back_subtasks), so it is no
	// reply of a person and lifts no pause at a spend limit.
	agent bool
}

// HandbackResult is a delivered handback.
type HandbackResult struct {
	Seq        int64             `json:"seq"`
	Parent     *model.TaskView   `json:"parent"`
	MarkedDone []string          `json:"marked_done,omitempty"`
	DoneErrors map[string]string `json:"done_errors,omitempty"`
}

// HandbackPreview composes the outcome of the given subtasks of parentID
// without sending anything. With addReady the parent's other ready subtasks
// (finished, outcome not sent) join the named ones, in delegation order, up
// to maxHandbackSubtasks: each handback wakes the parent's agent once, so
// one message for every ready outcome is the default the UI offers.
func (o *Orchestrator) HandbackPreview(ctx context.Context, parentID string, subtaskIDs []string, addReady bool) (*HandbackPreview, error) {
	family, err := o.st.ListSubtasks(ctx, strings.TrimSpace(parentID))
	if err != nil {
		return nil, err
	}
	handed := o.handedBackAt(ctx, family)
	ids := dedupeIDs(subtaskIDs)
	if addReady && len(ids) > 0 {
		named := make(map[string]bool, len(ids))
		for _, id := range ids {
			named[id] = true
		}
		for _, t := range family {
			if len(ids) >= maxHandbackSubtasks {
				break
			}
			if !named[t.ID] && handbackReady(t, handed) {
				ids = append(ids, t.ID)
			}
		}
	}
	parent, subs, err := o.handbackSubtasks(ctx, parentID, ids)
	if err != nil {
		return nil, err
	}
	text, refs := o.composeHandback(ctx, subs)
	included := make(map[string]bool, len(subs))
	summaries := make([]model.SubtaskSummary, 0, len(subs))
	for _, t := range subs {
		included[t.ID] = true
		summaries = append(summaries, o.subtaskSummary(ctx, t, handed))
	}
	ready := make([]model.SubtaskSummary, 0)
	open := 0
	for _, t := range family {
		switch {
		case t.Status.OpenSubtask():
			open++
		case !included[t.ID] && handbackReady(t, handed):
			ready = append(ready, o.subtaskSummary(ctx, t, handed))
		}
	}
	o.mu.Lock()
	ar, live := o.active[parent.ID]
	var agent *HandbackParentAgent
	if live {
		agent = handbackParentAgent(ar.run, ar.lastCall)
	}
	o.mu.Unlock()
	return &HandbackPreview{
		ParentID:     parent.ID,
		ParentTitle:  parent.Title,
		ParentStatus: parent.Status,
		ParentLive:   live,
		Text:         text,
		Subtasks:     summaries,
		Artifacts:    refs,
		Ready:        ready,
		OpenSubtasks: open,
		ParentAgent:  agent,
	}, nil
}

// handbackReady reports a subtask whose outcome can be sent and has not been.
func handbackReady(t model.Task, handed map[string]time.Time) bool {
	if t.Status != model.TaskReview && t.Status != model.TaskDone {
		return false
	}
	_, sent := handed[t.ID]
	return !sent
}

// handbackParentAgent reads the idle time and context of a live parent from
// its run and the newest model call its transcript reported.
func handbackParentAgent(run model.Run, last transcript.LastCall) *HandbackParentAgent {
	agent := &HandbackParentAgent{
		ContextTokens:   max(last.Prompt, 0),
		CacheTTLSeconds: int64(last.CacheTTL / time.Second),
	}
	idle := last.At
	if idle.IsZero() {
		idle = run.LastActivityAt
	}
	if !idle.IsZero() {
		idle = idle.UTC()
		agent.IdleSince = &idle
	}
	return agent
}

var msgOutcomeSent = i18n.Define("server.status.outcomeSent",
	`Outcome sent to the parent task "{title}".`,
	"Status line in a subtask's conversation. {title} is the task that delegated it.")

// SendHandback delivers the subtasks' outcome to the parent's live agent
// through the normal message path, with the subtasks' artifacts referenced,
// records the handback and optionally marks the subtasks done. Every refusal
// happens before anything is sent.
func (o *Orchestrator) SendHandback(ctx context.Context, parentID string, in HandbackInput) (*HandbackResult, error) {
	parent, subs, seq, err := o.sendHandback(ctx, parentID, in)
	if err != nil {
		return nil, err
	}
	result := &HandbackResult{Seq: seq}
	if in.MarkDone {
		for _, t := range subs {
			if t.Status == model.TaskDone {
				continue
			}
			if _, err := o.MarkDone(ctx, t.ID); err != nil {
				if result.DoneErrors == nil {
					result.DoneErrors = make(map[string]string)
				}
				result.DoneErrors[t.ID] = err.Error()
				continue
			}
			result.MarkedDone = append(result.MarkedDone, t.ID)
		}
	}
	o.publish(events.TaskUpdated, parent.ID, o.latestRunID(ctx, parent.ID), 0)
	view, err := o.GetTask(ctx, parent.ID)
	if err != nil {
		return nil, err
	}
	result.Parent = view
	return result, nil
}

// sendHandback is the send of SendHandback, up to the handback record.
func (o *Orchestrator) sendHandback(ctx context.Context, parentID string, in HandbackInput) (*model.Task, []model.Task, int64, error) {
	o.handbackMu.Lock()
	defer o.handbackMu.Unlock()
	parent, subs, err := o.handbackSubtasks(ctx, parentID, in.SubtaskIDs)
	if err != nil {
		return nil, nil, 0, err
	}
	if !in.Resend {
		if handed := o.handedBackAt(ctx, subs); len(handed) > 0 {
			var names []string
			for _, t := range subs {
				if at, ok := handed[t.ID]; ok {
					names = append(names, fmt.Sprintf("%q (sent %s)", t.SubtaskKey, at.Format(time.RFC3339)))
				}
			}
			return nil, nil, 0, &handbackError{ErrAlreadyHandedBack, fmt.Sprintf(
				"the outcome of %s was already sent to the parent; confirm to send it again",
				strings.Join(names, ", "))}
		}
	}
	if in.MarkDone {
		for _, t := range subs {
			if t.Status == model.TaskDone {
				continue
			}
			if err := o.rubricGate(ctx, t); err != nil {
				return nil, nil, 0, fmt.Errorf("subtask %q: %w", t.SubtaskKey, err)
			}
		}
	}
	if err := o.parentAcceptsHandback(ctx, *parent); err != nil {
		return nil, nil, 0, err
	}

	composed, refs := o.composeHandback(ctx, subs)
	text := strings.TrimSpace(in.Text)
	if text == "" {
		text = composed
	}
	if !strings.HasPrefix(text, strings.TrimSpace(HandbackHeading)) {
		// The protocol promises the parent this heading; an edit that dropped
		// it gets it back.
		text = HandbackHeading + strings.Join(subtaskKeys(subs), ", ") + "\n\n" + text
	}
	if len(text) > maxHandbackBytes {
		return nil, nil, 0, fmt.Errorf("%w: the outcome is %d KiB; shorten it to at most %d KiB",
			ErrInvalid, (len(text)+1023)/1024, maxHandbackBytes/1024)
	}
	artifactIDs := make([]string, 0, len(refs))
	for _, ref := range refs {
		artifactIDs = append(artifactIDs, ref.ID)
	}
	// The human hands the outcome back: it is their reply to the parent.
	seq, err := o.sendMessage(ctx, parent.ID, text, artifactIDs, nil, false, !in.agent)
	if err != nil {
		return nil, nil, 0, err
	}

	o.recordHandback(ctx, *parent, o.latestRunID(ctx, parent.ID), subs, msgOutcomeSent, map[string]any{
		"seq": seq, "artifacts": artifactIDs, "resend": in.Resend, "mark_done": in.MarkDone,
	})
	return parent, subs, seq, nil
}

// handbackSubtasks loads the parent and the requested subtasks in request
// order. Every id must be a subtask of parentID in review or done.
func (o *Orchestrator) handbackSubtasks(ctx context.Context, parentID string, subtaskIDs []string) (*model.Task, []model.Task, error) {
	parent, err := o.st.GetTask(ctx, strings.TrimSpace(parentID))
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, nil, fmt.Errorf("%w: task %s", ErrNotFound, parentID)
		}
		return nil, nil, err
	}
	if parent == nil {
		return nil, nil, fmt.Errorf("%w: task %s", ErrNotFound, parentID)
	}
	ids := dedupeIDs(subtaskIDs)
	if len(ids) == 0 {
		return nil, nil, fmt.Errorf("%w: name at least one subtask", ErrInvalid)
	}
	if len(ids) > maxHandbackSubtasks {
		return nil, nil, fmt.Errorf("%w: a handback carries at most %d subtasks", ErrInvalid, maxHandbackSubtasks)
	}
	subs := make([]model.Task, 0, len(ids))
	for _, id := range ids {
		t, err := o.st.GetTask(ctx, id)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, nil, err
		}
		if t == nil {
			return nil, nil, fmt.Errorf("%w: task %s", ErrNotFound, id)
		}
		if t.SubtaskKey == "" || t.ParentID != parent.ID {
			return nil, nil, fmt.Errorf("%w: task %s is not a subtask of task %s", ErrInvalid, id, parent.ID)
		}
		if t.Status != model.TaskReview && t.Status != model.TaskDone {
			return nil, nil, conflict("subtask %q is %s; its outcome can be sent once it is in review or done",
				t.SubtaskKey, t.Status)
		}
		subs = append(subs, *t)
	}
	return parent, subs, nil
}

// parentAcceptsHandback refuses a parent without a live agent, or whose agent
// cannot take a message right now.
func (o *Orchestrator) parentAcceptsHandback(ctx context.Context, parent model.Task) error {
	o.mu.Lock()
	ar, live := o.active[parent.ID]
	var run model.Run
	if live {
		run = ar.run
	}
	o.mu.Unlock()
	if !live {
		switch parent.Status {
		case model.TaskQueued, model.TaskStarting:
			return &handbackError{ErrParentBusy, fmt.Sprintf(
				"the parent task is %s and its agent is not up yet; try again when it is running", parent.Status)}
		}
		return &handbackError{ErrParentNotLive, fmt.Sprintf(
			"the parent task is %s and has no live agent; start a follow-up of it with this outcome instead", parent.Status)}
	}
	if o.client() == nil {
		return nil
	}
	target := run.AgentName
	if target == "" {
		target = run.PaneID
	}
	a, err := o.client().AgentGet(ctx, target)
	if err != nil {
		// Unknown state: let the delivery path decide.
		return nil
	}
	switch o.statusOf(ctx, run.AgentKind, target, a.AgentStatus) {
	case "working":
		return &handbackError{ErrParentBusy, "the parent's agent is mid-turn; try again when it settles"}
	case "blocked":
		return &handbackError{ErrParentBusy, "the parent's agent is waiting at a dialog; answer it, then try again"}
	}
	return nil
}

// composeHandback renders one section per subtask and collects the artifacts
// to reference, capped at maxArtifactRefs.
func (o *Orchestrator) composeHandback(ctx context.Context, subs []model.Task) (string, []model.ArtifactRef) {
	sections := make([]string, 0, len(subs))
	refs := make([]model.ArtifactRef, 0)
	seen := make(map[string]bool)
	notes, end := o.branchNotes(ctx, subs)
	for i, t := range subs {
		section, arts := o.subtaskOutcome(ctx, t)
		section += notes[t.ID]
		if i == len(subs)-1 {
			section += end
		}
		sections = append(sections, section)
		for _, a := range arts {
			if len(refs) < maxArtifactRefs && !seen[a.ID] {
				seen[a.ID] = true
				refs = append(refs, model.ArtifactRef{ID: a.ID, Title: a.Title, Type: a.Type, MIME: a.MIME})
			}
		}
	}
	return strings.Join(sections, "\n\n"), refs
}

// subtaskOutcome is one "## Subtask outcome: <key>" section: who did it, its
// status, its final reply, its artifacts, its changed files when a diff is
// available, and its rubric verdicts. Missing pieces are said, never fatal.
func (o *Orchestrator) subtaskOutcome(ctx context.Context, t model.Task) (string, []model.ArtifactSummary) {
	var b strings.Builder
	b.WriteString(HandbackHeading)
	b.WriteString(t.SubtaskKey)
	fmt.Fprintf(&b, "\nTask: %q (%s) · Agent: %s · Status: %s", t.Title, t.ID, o.subtaskAgentLabel(ctx, t), t.Status)

	b.WriteString("\n\n### Final reply\n")
	b.WriteString(o.subtaskFinalReply(ctx, t))

	arts, err := o.st.ListArtifacts(ctx, store.ArtifactFilter{TouchedByTask: t.ID, Limit: 50})
	if err != nil {
		o.log.Debug("handback: artifacts", "task", t.ID, "err", err)
		arts = nil
	}
	if len(arts) > 0 {
		b.WriteString("\n\n### Artifacts\n")
		for i, a := range arts {
			if i > 0 {
				b.WriteString("\n")
			}
			title := strings.Join(strings.Fields(a.Title), " ")
			if title == "" {
				title = "Untitled artifact"
			}
			fmt.Fprintf(&b, "- %s (%s, id %s, version %d)", title, a.Type, a.ID, a.Version)
		}
	}

	if files := o.taskChangedFiles(ctx, t, "subtask"); files != "" {
		b.WriteString("\n\n### Changed files\n")
		b.WriteString(files)
	}

	if len(t.Rubric) > 0 {
		b.WriteString(o.subtaskRubricVerdicts(ctx, t))
	}
	return b.String(), arts
}

func (o *Orchestrator) subtaskAgentLabel(ctx context.Context, t model.Task) string {
	kind := t.AgentKind
	if summary := o.profileSummary(ctx, t.ProfileID); summary != nil && strings.TrimSpace(summary.Name) != "" {
		if kind == "" {
			return strings.TrimSpace(summary.Name)
		}
		return fmt.Sprintf("%s (%s)", strings.TrimSpace(summary.Name), kind)
	}
	if kind == "" {
		return "unknown"
	}
	return kind
}

// subtaskFinalReply is the agent's last text reply of the latest run, capped
// at maxHandbackReplyBytes without splitting a UTF-8 rune.
func (o *Orchestrator) subtaskFinalReply(ctx context.Context, t model.Task) string {
	run, err := o.st.LatestRun(ctx, t.ID)
	if err != nil || run == nil {
		if err != nil {
			o.log.Debug("handback: latest run", "task", t.ID, "err", err)
		}
		return "(The subtask never ran, so there is no reply.)"
	}
	msg, err := o.st.LastAssistantText(ctx, run.ID)
	if err != nil {
		o.log.Debug("handback: final reply", "task", t.ID, "err", err)
	}
	note := ""
	if limit := o.limitError(ctx, run.ID); limit != nil {
		note = "(The subscription of this subtask reached its usage limit, which ended its turn: " + strings.TrimSpace(limit.Content) + ")"
	}
	if msg == nil {
		return nonEmpty(note, "(The agent's latest run has no text reply.)")
	}
	reply := capHandbackReply(strings.TrimSpace(msg.Content))
	if note != "" {
		reply += "\n\n" + note
	}
	return reply
}

func capHandbackReply(s string) string {
	if len(s) <= maxHandbackReplyBytes {
		return s
	}
	cut := maxHandbackReplyBytes - len(handbackReplyTruncated)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimRight(s[:cut], " \t\r\n") + handbackReplyTruncated
}

// taskChangedFiles summarises a task's diff, or returns "" when no diff is
// available (never started, not a git checkout, no snapshot, worktree
// removed, git failure). In a shared checkout with attribution only the files
// the task's own tool calls touched are listed. noun names the task in the
// text ("subtask" for a handback, "task" for an issue's fix section).
func (o *Orchestrator) taskChangedFiles(ctx context.Context, t model.Task, noun string) string {
	dctx, cancel := context.WithTimeout(ctx, handbackDiffTimeout)
	defer cancel()
	diff, err := o.TaskDiff(dctx, t.ID)
	if err != nil || diff == nil {
		if err != nil {
			o.log.Debug("handback: diff", "task", t.ID, "err", err)
		}
		return ""
	}
	files := diff.Files
	others := 0
	if diff.Mode == model.DiffModeSnapshot && diff.Attributed {
		touched := make([]model.DiffFile, 0, len(files))
		for _, f := range files {
			if f.Touched {
				touched = append(touched, f)
			}
		}
		others = len(files) - len(touched)
		files = touched
	}
	var b strings.Builder
	adds, dels := 0, 0
	for _, f := range files {
		adds += f.Additions
		dels += f.Deletions
	}
	switch {
	case len(files) == 0:
		b.WriteString("No changed files")
	default:
		fmt.Fprintf(&b, "%d file%s, +%d −%d", len(files), pluralSuffix(len(files)), adds, dels)
	}
	switch diff.Mode {
	case model.DiffModeWorktree:
		if diff.Branch != "" {
			fmt.Fprintf(&b, ", on branch %s (its own worktree)", diff.Branch)
		} else {
			b.WriteString(", in its own worktree")
		}
	default:
		b.WriteString(", in the shared checkout since the " + noun + " started")
		if !diff.Attributed && len(files) > 0 {
			b.WriteString(" (may include other tasks' edits)")
		}
	}
	b.WriteString(".")
	for i, f := range files {
		if i == maxHandbackFiles {
			fmt.Fprintf(&b, "\n- …and %d more", len(files)-maxHandbackFiles)
			break
		}
		if f.Binary {
			fmt.Fprintf(&b, "\n- %s %s (binary)", f.Status, f.Path)
			continue
		}
		fmt.Fprintf(&b, "\n- %s %s (+%d −%d)", f.Status, f.Path, f.Additions, f.Deletions)
	}
	if others > 0 {
		fmt.Fprintf(&b, "\n%d other file%s changed in the checkout meanwhile, not by this %s's file edits.",
			others, pluralSuffix(others), noun)
	}
	return b.String()
}

// subtaskRubricVerdicts lists the definition of done with the human's
// sign-off per criterion.
func (o *Orchestrator) subtaskRubricVerdicts(ctx context.Context, t model.Task) string {
	checks, err := o.st.ListRubricChecks(ctx, t.ID)
	if err != nil {
		o.log.Debug("handback: rubric checks", "task", t.ID, "err", err)
	}
	byPos := make(map[int]model.RubricCheck, len(checks))
	for _, c := range checks {
		byPos[c.Position] = c
	}
	passed := 0
	var lines strings.Builder
	for i, criterion := range t.Rubric {
		c, ok := byPos[i]
		mark := " "
		if ok && c.State == model.RubricStatePass {
			mark = "x"
			passed++
		}
		fmt.Fprintf(&lines, "\n- [%s] %s", mark, oneLineClip(criterion, 300))
		if ok && strings.TrimSpace(c.Note) != "" {
			fmt.Fprintf(&lines, " (%s)", oneLineClip(c.Note, 300))
		}
	}
	return fmt.Sprintf("\n\n### Definition of done (%d of %d confirmed by the human)%s",
		passed, len(t.Rubric), lines.String())
}

// handedBackAt reads the handback record of the given subtasks. A read error
// is logged and treated as "never sent".
func (o *Orchestrator) handedBackAt(ctx context.Context, subs []model.Task) map[string]time.Time {
	ids := make([]string, 0, len(subs))
	for _, t := range subs {
		ids = append(ids, t.ID)
	}
	handed, err := o.st.HandedBackAt(ctx, ids)
	if err != nil {
		o.log.Debug("handback: read record", "err", err)
		return map[string]time.Time{}
	}
	return handed
}

func subtaskKeys(subs []model.Task) []string {
	keys := make([]string, 0, len(subs))
	for _, t := range subs {
		keys = append(keys, t.SubtaskKey)
	}
	return keys
}
