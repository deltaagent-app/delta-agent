package orchestrator

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// The one state of an Agent thread: it needs its person, works, or is recent.
//
//   - It is decided here alone, from what is stored now (store.ThreadFacts), each
//     time somebody asks: the list, its counts, one thread and a notification
//     cannot disagree, and nothing has to be corrected after a restart or a
//     change made in Work.
//   - A reason counts only when this person may act on it. Their account is
//     read as it is now (ownerReader), so a project they lost takes its tasks,
//     actions and plan out of their threads.
//   - Reading a thread ends nothing. A reason ends when it is dealt with; an
//     unanswered reply, a failure and a usage limit also when the person says so
//     (HandleThread), until the next one.

// threadNeeds is the state of a thread from its facts, with every reason, also
// those that were marked as handled.
type threadNeeds struct {
	reasons []model.ThreadReason
	working bool
}

// waiting are the reasons that still count, the longest waiting first.
func (n threadNeeds) waiting(f *store.ThreadFacts) []model.ThreadReason {
	out := slices.DeleteFunc(slices.Clone(n.reasons), func(r model.ThreadReason) bool { return f.Handled[r.Handle] })
	slices.SortStableFunc(out, func(a, b model.ThreadReason) int { return a.Since.Compare(b.Since) })
	return out
}

func handleReply(seq int64) string { return "reply:" + strconv.FormatInt(seq, 10) }
func handleTurn(seq int64) string  { return "failed:" + strconv.FormatInt(seq, 10) }
func handleTask(t store.OpenTask) string {
	return "task:" + t.ID + ":" + strconv.FormatInt(t.StatusEvent, 10)
}

// handleLimit names one stop at a usage limit. After the reset it is another
// one, so a person who waited for that is asked again.
func handleLimit(t store.OpenTask) string {
	h := "limit:" + t.ID + ":" + strconv.FormatInt(t.Limit.Since.UnixMilli(), 10)
	if t.Limit.Reset {
		h += ":reset"
	}
	return h
}

// threadFacts are the stored facts with, for each task, the usage limit that
// stopped it.
func (o *Orchestrator) threadFacts(ctx context.Context, owner, only string) (map[string]*store.ThreadFacts, error) {
	facts, err := o.st.ThreadFacts(ctx, owner, only)
	if err != nil {
		return nil, err
	}
	for _, f := range facts {
		for i := range f.Tasks {
			t := &f.Tasks[i]
			if !t.Limited {
				continue
			}
			task, err := o.st.GetTask(ctx, t.ID)
			if errors.Is(err, store.ErrNotFound) || err == nil && task == nil {
				continue
			}
			if err != nil {
				return nil, err
			}
			if t.Limit, err = o.latestLimitStop(ctx, *task); err != nil {
				return nil, err
			}
		}
	}
	return facts, nil
}

// threadNeedsOf decides about a thread. off: its agent cannot be used now, so
// the thread is read-only. The reader is its owner, the zero one when they
// may not ask an agent at all.
func (o *Orchestrator) threadNeedsOf(f *store.ThreadFacts, off bool, reader SourceReader, allowed bool) threadNeeds {
	n := threadNeeds{working: f.Pending}
	add := func(reason string, since time.Time, task *model.AgentTaskRef, handle string) {
		n.reasons = append(n.reasons, model.ThreadReason{Reason: reason, Since: since, Task: task, Handle: handle})
	}
	writable := allowed && !off
	if writable && f.Failed != nil {
		add(model.NeedsReplyFailed, f.Failed.At, nil, handleTurn(f.Failed.Turn))
	}
	if writable && f.Reply != nil && len(replyOptions(f.Reply.Content)) > 0 {
		add(model.NeedsReply, f.Reply.At, nil, handleReply(f.Reply.Seq))
	}
	asks := map[string]bool{}
	for _, t := range f.Tasks {
		if !reader.reaches(t.ProjectID) {
			continue
		}
		reason, handle := "", ""
		since := t.At
		switch {
		case t.Limit != nil:
			reason, handle, since = model.NeedsLimit, handleLimit(t), t.Limit.Since
			// The queue starts it after the reset.
			n.working = n.working || t.Limit.Queued
		case t.Status == model.TaskNeedsInput:
			reason = needsOfTask(o.taskWaitsFor(t.ID).kind)
		case t.Status == model.TaskFailed:
			reason, handle = model.NeedsTaskFailed, handleTask(t)
		case t.Status == model.TaskReview:
			// A question may still close itself, or take the next one
			// (followUpEvent).
			if q := t.Question; q == nil || q.Pending == "" && q.Held != "" {
				reason = model.NeedsReview
			}
		}
		if reason == "" {
			n.working = true
		} else if allowed && reader.writes(t.ProjectID) {
			asks[t.ID] = t.Status == model.TaskNeedsInput
			add(reason, since, &model.AgentTaskRef{ID: t.ID, Title: t.Title, Status: t.Status}, handle)
		}
	}
	for _, act := range f.Actions {
		a := findAgentAction(act.Name)
		if a == nil {
			continue
		}
		free := a.makesProject || (a.note || a.ofPerson || a.instance) && act.ProjectID == "" // about no project (yet)
		if !act.Waiting {
			n.working = n.working || free && allowed || reader.reaches(act.ProjectID)
			continue
		}
		// An answer that waits for approval is about the question its task
		// asks, which counts already.
		if !writable || a.autopilot || act.Name == answerTaskName && asks[act.TaskID] {
			continue
		}
		if a.sensitive != nil && a.sensitive.permits(reader) != nil {
			continue
		}
		if a.makesProject && reader.CreatesProjects || free && !a.makesProject || !free && reader.writes(act.ProjectID) && (!a.admin || reader.ChangesChecks) && (!a.settings || reader.CreatesProjects) {
			add(model.NeedsApproval, act.At, nil, "")
		}
	}
	if p := f.Plan; p != nil {
		mine := reader.writes(p.ProjectID)
		if p.ProjectID == "" {
			mine = reader.CreatesProjects
		}
		switch {
		case !p.Draft:
			n.working = n.working || mine
		case writable && mine:
			add(model.NeedsPlan, p.At, nil, "")
		}
	}
	return n
}

// needsOfTask is the reason for what a task in needs_input waits for.
func needsOfTask(kind string) string {
	switch kind {
	case waitsQuestion:
		return model.NeedsQuestion
	case waitsPermission:
		return model.NeedsPermission
	case waitsSpend:
		return model.NeedsSpendLimit
	}
	return model.NeedsInput
}

// describeThread is describeThreads for one thread.
func (o *Orchestrator) describeThread(ctx context.Context, owner string, t *model.AgentThread) error {
	return o.describeThreads(ctx, owner, t.ID, t)
}

// describeThreads puts on threads of the owner what is decided on each read:
// whether their agent can be used, and their state. only is the ID of an only
// thread, "" for more.
func (o *Orchestrator) describeThreads(ctx context.Context, owner, only string, threads ...*model.AgentThread) error {
	if err := o.describeThreadAgents(ctx, owner, threads...); err != nil {
		return err
	}
	reader, allowed, err := o.ownerReader(ctx, owner, "")
	if err != nil {
		return err
	}
	facts, err := o.threadFacts(ctx, owner, only)
	if err != nil {
		return err
	}
	for _, t := range threads {
		t.State, t.NeedsYou = model.ThreadRecent, nil
		f := facts[t.ID]
		if f == nil {
			continue
		}
		n := o.threadNeedsOf(f, t.AgentOff != "", reader, allowed)
		if waiting := n.waiting(f); len(waiting) > 0 {
			t.State = model.ThreadNeedsYou
			t.NeedsYou = &model.ThreadNeeds{ThreadReason: waiting[0], Count: len(waiting), Others: waiting[1:]}
		} else if n.working {
			t.State = model.ThreadWorking
		}
	}
	return nil
}

// threadWaitsFor reports whether a thread waits for its owner for one of the
// reasons, as their list says it.
func (o *Orchestrator) threadWaitsFor(ctx context.Context, owner, thread string, reasons ...string) (bool, error) {
	t, err := o.st.GetThreadSummary(ctx, owner, thread)
	if err == nil {
		err = o.describeThread(ctx, owner, &t)
	}
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil || t.NeedsYou == nil {
		return false, err
	}
	return slices.ContainsFunc(append([]model.ThreadReason{t.NeedsYou.ThreadReason}, t.NeedsYou.Others...),
		func(r model.ThreadReason) bool { return slices.Contains(reasons, r.Reason) }), nil
}

// --- the list ---------------------------------------------------------------------

// maxThreadPage is the most threads a page has beside those that need the
// person.
const maxThreadPage = 200

// ThreadQuery selects threads of a person.
type ThreadQuery struct {
	// Q is a literal part of the title or a message.
	Q        string
	Archived bool
	// Agent is an agent's ID, BuiltinAgentID, or "" for the threads with any.
	Agent string
	// Limit pages the list, 0 for all of it. Threads that need the person are
	// all on the first page, whatever it says. Cursor is a page's NextCursor.
	Limit  int
	Cursor string
}

func agentKey(t *model.AgentThread) string { return cmp.Or(t.AgentID, BuiltinAgentID) }

// ListThreads are the owner's threads with all their agents: those that need
// them, the longest waiting first, then those that work and the others, each
// by last activity.
func (o *Orchestrator) ListThreads(ctx context.Context, owner string, in ThreadQuery) (*model.ThreadList, error) {
	if in.Limit < 0 || in.Limit > maxThreadPage {
		return nil, fmt.Errorf("%w: limit must be 1 to %d", ErrInvalid, maxThreadPage)
	}
	var after *model.AgentThread
	if in.Cursor != "" {
		if after = threadOfCursor(in.Cursor); after == nil {
			return nil, fmt.Errorf("%w: cursor is not one this list gave", ErrInvalid)
		}
	}
	q := strings.TrimSpace(in.Q)
	threads, err := o.st.ListThreads(ctx, owner, q, in.Archived)
	if err != nil {
		return nil, err
	}
	// The counts are about every active thread, whatever the list shows.
	active := threads
	if q != "" || in.Archived {
		if active, err = o.st.ListThreads(ctx, owner, "", false); err != nil {
			return nil, err
		}
	}
	refs := make([]*model.AgentThread, 0, len(threads)+len(active))
	for i := range threads {
		refs = append(refs, &threads[i])
	}
	if q != "" || in.Archived {
		for i := range active {
			refs = append(refs, &active[i])
		}
	}
	if err := o.describeThreads(ctx, owner, "", refs...); err != nil {
		return nil, err
	}
	out := &model.ThreadList{Threads: []model.AgentThread{}, NeedsYou: model.ThreadNeedsCount{Agents: map[string]int{}}}
	for i := range active {
		if t := &active[i]; t.State == model.ThreadNeedsYou {
			out.NeedsYou.Total++
			out.NeedsYou.Agents[agentKey(t)]++
			if in.Agent != "" && agentKey(t) != in.Agent {
				out.NeedsYou.OtherAgents++
			}
		}
	}
	threads = slices.Clone(threads)
	slices.SortFunc(threads, compareThreads)
	rest := 0
	for _, t := range threads {
		if in.Agent != "" && agentKey(&t) != in.Agent {
			continue
		}
		if after != nil && (t.State == model.ThreadNeedsYou || compareThreads(t, *after) <= 0) {
			continue
		}
		if t.State != model.ThreadNeedsYou {
			if in.Limit > 0 && rest == in.Limit {
				out.NextCursor = cursorOfThread(out.Threads[len(out.Threads)-1])
				break
			}
			rest++
		}
		out.Threads = append(out.Threads, t)
	}
	return out, nil
}

var threadRank = map[string]int{model.ThreadNeedsYou: 0, model.ThreadWorking: 1, model.ThreadRecent: 2}

func compareThreads(a, b model.AgentThread) int {
	c := cmp.Compare(threadRank[a.State], threadRank[b.State])
	if c == 0 && a.NeedsYou != nil && b.NeedsYou != nil {
		c = a.NeedsYou.Since.Compare(b.NeedsYou.Since)
	} else if c == 0 {
		c = b.LastActivityAt.Compare(a.LastActivityAt)
	}
	return cmp.Or(c, cmp.Compare(a.ID, b.ID))
}

// cursorOfThread is the place in the list right after t, which does not need
// the person.
func cursorOfThread(t model.AgentThread) string {
	return base64.RawURLEncoding.EncodeToString(fmt.Appendf(nil, "%s %d %s", t.State, t.LastActivityAt.UnixMilli(), t.ID))
}

func threadOfCursor(cursor string) *model.AgentThread {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	part := strings.Split(string(raw), " ")
	if err != nil || len(part) != 3 || part[0] != model.ThreadWorking && part[0] != model.ThreadRecent {
		return nil
	}
	at, err := strconv.ParseInt(part[1], 10, 64)
	if err != nil {
		return nil
	}
	return &model.AgentThread{ID: part[2], State: part[0], LastActivityAt: time.UnixMilli(at).UTC()}
}

// --- marking as handled -----------------------------------------------------------

// HandleThread ends one reason a thread waits for, named by its handle, without
// acting on it: a reply nobody answered, a failure, or a usage limit. What the thread waits
// for otherwise has no handle. Repeating it is safe; a handle of something that
// passed is refused, so a page that is behind marks nothing else.
func (o *Orchestrator) HandleThread(ctx context.Context, owner, id, handle string) (*model.AgentThread, error) {
	if handle == "" {
		return nil, fmt.Errorf("%w: handle is required", ErrInvalid)
	}
	t, err := o.st.GetThreadSummary(ctx, owner, id)
	if err != nil {
		return nil, err
	}
	if err := o.describeThreadAgents(ctx, owner, &t); err != nil {
		return nil, err
	}
	reader, allowed, err := o.ownerReader(ctx, owner, "")
	if err != nil {
		return nil, err
	}
	facts, err := o.threadFacts(ctx, owner, id)
	if err != nil {
		return nil, err
	}
	f := facts[id]
	if f == nil || !slices.ContainsFunc(o.threadNeedsOf(f, t.AgentOff != "", reader, allowed).reasons,
		func(r model.ThreadReason) bool { return r.Handle == handle }) {
		return nil, conflict("the thread no longer waits for this")
	}
	changed, err := o.st.HandleThreadItem(ctx, owner, id, handle)
	if err := o.threadChanged(owner, id, changed, err); err != nil {
		return nil, err
	}
	if t, err = o.st.GetThreadSummary(ctx, owner, id); err != nil {
		return nil, err
	}
	return &t, o.describeThread(ctx, owner, &t)
}

// --- telling open pages -----------------------------------------------------------

// showTaskChanges tells the owners of threads that started any of the tasks
// that what their thread shows of it changed. A running task changes all the
// time, so only a change of what decides the state counts. Callers hold
// followUps.pass.
func (o *Orchestrator) showTaskChanges(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	started, err := o.st.ThreadsOfTasks(ctx, ids...)
	if err != nil {
		return err
	}
	f := &o.followUps
	shows, changed := map[string]string{}, map[string]bool{}
	for _, t := range started {
		if _, ok := shows[t.TaskID]; !ok {
			if shows[t.TaskID], err = o.shownOfTask(ctx, t.TaskID); err != nil {
				return err
			}
			changed[t.TaskID] = shows[t.TaskID] == "" || f.shown[t.TaskID] != shows[t.TaskID]
		}
	}
	told := map[string]bool{}
	for _, t := range started {
		if changed[t.TaskID] && !told[t.ThreadID] {
			told[t.ThreadID] = true
			_ = o.threadChanged(t.Owner, t.ThreadID, true, nil)
		}
	}
	for id, s := range shows {
		if s == "" {
			delete(f.shown, id)
			continue
		}
		if f.shown == nil {
			f.shown = map[string]string{}
		}
		f.shown[id] = s
	}
	return nil
}

// shownOfTask is what decides the state of a thread about a task, "" once it
// is over.
func (o *Orchestrator) shownOfTask(ctx context.Context, id string) (string, error) {
	t, err := o.st.GetTask(ctx, id)
	if errors.Is(err, store.ErrNotFound) || err == nil && (t == nil || t.Status == model.TaskDone || t.Status == model.TaskStopped) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	s := []string{string(t.Status), t.ProjectID, t.Title}
	if t.Status == model.TaskNeedsInput {
		s = append(s, o.taskWaitsFor(id).kind)
	}
	if t.Question != nil {
		s = append(s, t.Question.Pending, t.Question.Held)
	}
	stop, err := o.latestLimitStop(ctx, *t)
	if err != nil {
		return "", err
	}
	if stop != nil {
		s = append(s, stop.Since.String(), strconv.FormatBool(stop.Reset))
	}
	return strings.Join(s, "\x00"), nil
}
