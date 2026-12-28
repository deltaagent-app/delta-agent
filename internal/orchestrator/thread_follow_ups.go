package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/store"
)

// What became of the tasks an agent of Agent mode started, told to the thread
// that started them. When such a task comes to review, fails or waits for a
// person, or its request is merged on the Git host, its thread gets one turn
// that nobody typed.
//
//   - publish marks the task that changed, and this loop looks what it has to
//     tell (followUpEvent). Each piece of news has a key per task and run, so
//     it is recorded once (agentTaskSettled), and found again after a restart
//     by looking at every resting task.
//   - News that arrives within a short time, or while a turn runs, is told
//     together. What no longer holds by then is dropped: a question somebody
//     answered, a task the person took up again.
//   - mayFollowUp says how often an agent goes on by itself, and that a paused
//     one does not (agentMayGoOn). Without a limit on its turns only a loop
//     stops it: turns that tell nothing new. Beyond that the turn is admitted as a
//     schedule's run is: the pause, the plan, the spend limits with the
//     automation limit, a slot. Refused, the news stays pending and goes out
//     later with what came in since.
//   - The turn is sent what Delta Agent itself knows of the tasks (taskNews) and
//     nothing their agents wrote, so it is no reason for its changes to wait.
//     Reading a result with get_task still is.
//   - A turn that a restart cut off is done over (store.TurnRecord.Again).

const (
	turnNewsRole = "tasks"

	// followUpMessage opens an automatic turn. What it is about is sent
	// beside it and not kept: it names tasks of projects.
	followUpMessage = "[Automatic message from Delta Agent, not from the person: tasks in this conversation have news.]"

	// maxNewsTasks bounds how many tasks one turn is told about.
	maxNewsTasks = 20
	// followUpBoot is when a server first looks at every resting task.
	followUpBoot = 10 * time.Second
)

// followUps is the state of the loop. mu is a leaf lock: publish takes it
// under o.mu.
type followUps struct {
	mu      sync.Mutex
	changed map[string]struct{}
	// after holds a thread back whose turn was just refused.
	after map[string]time.Time
	kick  chan struct{}
	once  sync.Once

	// pass runs one pass at a time and guards the rest: scanned is when every
	// resting task was last looked at.
	pass    sync.Mutex
	scanned time.Time
	// explained is, per task, the end of a turn that noteSilentLimit has
	// looked at.
	explained map[string]string
	// shown is what threads last showed of the tasks they started
	// (showTaskChanges), guarded by pass.
	shown map[string]string
}

// noteAgentTask marks a task that may have news for a thread. publish calls it,
// often under o.mu, so it only records the id.
func (o *Orchestrator) noteAgentTask(taskID string) {
	if taskID == "" {
		return
	}
	f := &o.followUps
	f.mu.Lock()
	if f.changed == nil {
		f.changed = map[string]struct{}{}
	}
	f.changed[taskID] = struct{}{}
	f.mu.Unlock()
	o.kickFollowUps()
}

func (o *Orchestrator) kickFollowUps() {
	select {
	case o.followUps.kick <- struct{}{}:
	default:
	}
}

// startFollowUpLoop runs SyncFollowUps from construction until Close.
func (o *Orchestrator) startFollowUpLoop() {
	if o.st == nil {
		return
	}
	o.followUps.once.Do(func() {
		go func() {
			// What a stopped server left waits for the first settled minute of
			// this one: its tasks are taken up again meanwhile.
			timer := time.NewTimer(followUpBoot)
			defer timer.Stop()
			for {
				select {
				case <-o.schedCtx.Done():
					return
				case <-o.followUps.kick:
				case <-timer.C:
				}
				timer.Reset(o.SyncFollowUps(o.schedCtx, time.Now()))
			}
		}()
	})
}

// SyncFollowUps records the news of tasks that changed since the last call,
// starts the turns that are due and tells the owners of threads that wait for
// them. It returns when it has to run again without a change.
func (o *Orchestrator) SyncFollowUps(ctx context.Context, now time.Time) time.Duration {
	o.followUps.pass.Lock()
	defer o.followUps.pass.Unlock()
	return o.followUpPass(ctx, now)
}

// followUpPass is SyncFollowUps for a caller that holds followUps.pass, as
// tests do to keep the loop still.
func (o *Orchestrator) followUpPass(ctx context.Context, now time.Time) time.Duration {
	if ctx.Err() != nil || o.isClosed() || o.st == nil {
		return time.Minute
	}
	next := o.noteSettledTasks(ctx, now)
	pending, err := o.st.PendingFollowUps(ctx)
	if err != nil {
		o.followUpProblem(ctx, "read what waits", err)
		return o.timing.followUpRetry
	}
	for len(pending) > 0 {
		n := 1
		for n < len(pending) && pending[n].ThreadID == pending[0].ThreadID {
			n++
		}
		wait, err := o.followUpThread(ctx, pending[:n], now)
		if err != nil {
			o.followUpProblem(ctx, "tell a thread", err)
			wait = o.timing.followUpRetry
		}
		if wait > 0 {
			next = min(next, wait)
		}
		pending = pending[n:]
	}
	o.announceFollowUps(ctx)
	return max(next, time.Millisecond)
}

func (o *Orchestrator) followUpProblem(ctx context.Context, doing string, err error) {
	if ctx.Err() == nil && !o.isClosed() {
		o.log.Warn("Agent follow-up: "+doing, "err", err)
	}
}

// --- what a task has to tell ------------------------------------------------------

// noteSettledTasks records the news of the tasks that changed, and now and then
// of every resting one: that finds what a stopped server missed. It returns when
// to look again at what could not be told yet, or the time to the next full look.
func (o *Orchestrator) noteSettledTasks(ctx context.Context, now time.Time) time.Duration {
	f := &o.followUps
	f.mu.Lock()
	changed := f.changed
	f.changed = nil
	f.mu.Unlock()
	var ids []string
	for id := range changed {
		ids = append(ids, id)
	}
	if err := o.showTaskChanges(ctx, ids); err != nil {
		o.followUpProblem(ctx, "show changed tasks", err)
		for id := range changed {
			o.noteAgentTask(id)
		}
		return o.timing.followUpRetry
	}
	full := now.Sub(f.scanned) >= o.timing.followUpScan
	if !full && len(ids) == 0 {
		return o.timing.followUpScan - now.Sub(f.scanned)
	}
	if full {
		ids = nil
	}
	resting, err := o.restingTasks(ctx, ids...)
	if err == nil {
		err = o.noteMergedTasks(ctx, ids...)
	}
	if err == nil {
		err = o.noteFinishedChecks(ctx, ids...)
	}
	if err == nil {
		err = o.noteReadyBakeOffs(ctx, ids...)
	}
	if err != nil {
		o.followUpProblem(ctx, "look for settled tasks", err)
		for id := range changed {
			o.noteAgentTask(id)
		}
		return o.timing.followUpRetry
	}
	if full {
		f.scanned = now
	}
	next := o.timing.followUpScan
	for _, t := range resting {
		event := ""
		if !o.noteSilentLimit(ctx, t, now) {
			event = o.followUpEvent(t, now)
		}
		if event == "" {
			o.markAgentTask(t.TaskID)
			next = min(next, o.timing.followUpQuiet)
			continue
		}
		known, err := o.st.HasFollowUp(ctx, t.TaskID, t.RunID, event)
		if err == nil && !known {
			err = o.agentTaskSettled(ctx, settledAgentTask{
				Owner: t.Owner, Thread: t.Thread, Archived: t.ThreadArchived, Action: t.Action, Task: t.TaskID, Run: t.RunID, Event: event, At: t.StatusAt,
			})
		}
		if err != nil {
			o.followUpProblem(ctx, "record a settled task", err)
			o.markAgentTask(t.TaskID)
			next = min(next, o.timing.followUpRetry)
		}
	}
	return next
}

// noteMergedTasks records the merges that request_merges.go noticed as news of
// their threads, among ids or of every task without ids. Each is found until it
// is recorded, so a restart in between loses none and repeats none.
func (o *Orchestrator) noteMergedTasks(ctx context.Context, ids ...string) error {
	unheard, err := o.st.UnheardMerges(ctx, ids...)
	if err != nil {
		return err
	}
	for _, m := range unheard {
		known := m.Old
		if !known {
			if known, err = o.st.KnowsOfMerge(ctx, m.Thread, m.TaskID, m.Merge.URL); err != nil {
				return err
			}
		}
		if !known {
			// A request of another branch says nothing about the task's own
			// one. In a shared checkout the branch may have changed since.
			_, ref, err := o.taskBranch(ctx, m.TaskID)
			if err != nil && !errors.Is(err, ErrNoBranch) && !errors.Is(err, ErrNotFound) {
				return err
			}
			known = err != nil || ref.Isolated && ref.Branch != m.Merge.Branch
		}
		at := m.Merge.MergedAt
		if now := time.Now(); at.IsZero() || at.After(now) {
			at = now
		}
		if err := o.agentTaskSettled(ctx, settledAgentTask{
			Owner: m.Owner, Thread: m.Thread, Archived: m.ThreadArchived, Known: known, Action: m.Action,
			Task: m.TaskID, Run: m.RunID, Event: model.FollowUpMerged + ":" + m.Merge.URL, At: at,
		}); err != nil {
			return err
		}
	}
	return nil
}

// mergeStands reports whether a merge is still news for its thread, whatever
// the task does meanwhile.
func (o *Orchestrator) mergeStands(ctx context.Context, reader SourceReader, agent *model.ThreadAgent, f model.AgentFollowUp) (bool, error) {
	task, err := o.st.GetTask(ctx, f.TaskID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil || task == nil {
		return false, err
	}
	m := task.MergeFollow
	if m == nil || m.Merge == nil || model.FollowUpMerged+":"+m.Merge.URL != f.Event ||
		!reader.reaches(task.ProjectID) || !agent.Allows(task.ProjectID) {
		return false, nil
	}
	knows, err := o.st.KnowsOfMerge(ctx, f.ThreadID, f.TaskID, m.Merge.URL)
	return !knows, err
}

// noteFinishedChecks records that the checks an agent ran are finished, however
// they ended, as news of its thread. As with a merge, each is found until it is
// recorded.
func (o *Orchestrator) noteFinishedChecks(ctx context.Context, ids ...string) error {
	unheard, err := o.st.UnheardChecks(ctx, ids...)
	if err != nil {
		return err
	}
	for _, c := range unheard {
		if err := o.agentTaskSettled(ctx, settledAgentTask{
			Owner: c.Owner, Thread: c.Thread, Archived: c.ThreadArchived, Action: c.Action,
			Task: c.TaskID, Run: c.RunID, Event: model.FollowUpChecks + ":" + c.Action, At: c.At,
		}); err != nil {
			return err
		}
	}
	return nil
}

// checksStand reports whether the checks that an agent ran are still news for
// its thread: whatever the task does meanwhile, the agent said it would hear.
func (o *Orchestrator) checksStand(ctx context.Context, reader SourceReader, agent *model.ThreadAgent, f model.AgentFollowUp) (bool, error) {
	task, err := o.st.GetTask(ctx, f.TaskID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil || task == nil {
		return false, err
	}
	return reader.reaches(task.ProjectID) && agent.Allows(task.ProjectID), nil
}

// noteReadyBakeOffs records that the contenders of a bake-off that an agent
// created have all settled, as news of its thread: once for a bake-off.
func (o *Orchestrator) noteReadyBakeOffs(ctx context.Context, ids ...string) error {
	unheard, err := o.st.UnheardBakeOffs(ctx, ids...)
	if err != nil {
		return err
	}
	for _, b := range unheard {
		if err := o.agentTaskSettled(ctx, settledAgentTask{
			Owner: b.Owner, Thread: b.Thread, Archived: b.ThreadArchived, Action: b.Action,
			Task: b.TaskID, Run: b.RunID, Event: model.FollowUpBakeOff + ":" + b.BakeOffID, At: b.At,
		}); err != nil {
			return err
		}
	}
	return nil
}

// bakeOffStands reports whether a ready bake-off is still news for its
// thread: nobody has decided it, and its project is in reach.
func (o *Orchestrator) bakeOffStands(ctx context.Context, reader SourceReader, agent *model.ThreadAgent, f model.AgentFollowUp) (bool, error) {
	_, id, _ := strings.Cut(f.Event, ":")
	b, err := o.st.GetBakeOff(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil || b.Decision != nil {
		return false, err
	}
	if _, err := o.st.GetTask(ctx, f.TaskID); errors.Is(err, store.ErrNotFound) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return reader.reaches(b.ProjectID) && agent.Allows(b.ProjectID), nil
}

// markAgentTask is noteAgentTask for the loop itself: the next pass looks at
// the task again, and is not brought forward.
func (o *Orchestrator) markAgentTask(taskID string) {
	f := &o.followUps
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.changed == nil {
		f.changed = map[string]struct{}{}
	}
	f.changed[taskID] = struct{}{}
}

// restingTasks are store.RestingTasks as they stand between two changes. A
// change writes the status and then its timeline event, both under o.mu: one
// read in the middle would name the news after the event before it.
func (o *Orchestrator) restingTasks(ctx context.Context, ids ...string) ([]store.RestingTask, error) {
	first, err := o.st.RestingTasks(ctx, ids...)
	if err != nil || len(first) == 0 {
		return nil, err
	}
	o.mu.Lock()
	o.mu.Unlock() //nolint:staticcheck // waits for a change under way
	again := make([]string, len(first))
	for i, t := range first {
		again[i] = t.TaskID
	}
	second, err := o.st.RestingTasks(ctx, again...)
	if err != nil {
		return nil, err
	}
	var out []store.RestingTask
	for _, t := range first {
		if slices.Contains(second, t) {
			out = append(out, t)
		} else {
			o.noteAgentTask(t.TaskID)
		}
	}
	return out, nil
}

// followUpEvent names what a resting task has to tell now
// (model.AgentFollowUp.Event), "" when that is not certain yet. The same news
// has the same name whenever it is asked, after a restart too.
func (o *Orchestrator) followUpEvent(t store.RestingTask, now time.Time) string {
	at := strconv.FormatInt(t.StatusEvent, 10)
	switch t.Status {
	case model.TaskDone:
		return model.FollowUpAnswered
	case model.TaskReview:
		if t.Asked && (t.Question.Pending != "" || t.Question.Held == "") {
			return "" // the next question is still to be asked, or it may close (question_done.go)
		}
		return model.FollowUpReview + ":" + at
	case model.TaskFailed:
		return model.FollowUpFailed
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	ar := o.active[t.TaskID]
	switch {
	case ar == nil || ar.ended || ar.run.ID != t.RunID || ar.task.Status != model.TaskNeedsInput:
		return "" // not taken up yet after a restart, or moving on
	case ar.spend.paused:
		return model.FollowUpStuck + ":" + at
	case ar.dialog != nil:
		return model.FollowUpQuestion + ":" + at + ":" + ar.dialog.ID
	case now.Sub(ar.task.UpdatedAt) < o.timing.followUpQuiet:
		return "" // what it asks is still being read, or a rule answers it
	}
	return model.FollowUpStuck + ":" + at
}

// settledAgentTask is a task that an agent of Agent mode set to work and that
// came to rest: it waits for review, failed, or waits for a person. Or its
// request was merged, or the checks that an agent ran for it are finished.
type settledAgentTask struct {
	Owner, Thread string
	Archived      bool
	// Known: nobody has to be told, and it is no activity.
	Known bool
	// Action is the latest one that started or retried the task, or the one
	// that ran its checks.
	Action, Task, Run string
	// Event names the news: model.AgentFollowUp.Event.
	Event string
	// At is when its status changed, or when it was merged.
	At time.Time
}

// agentTaskSettled is called for each time a task that an agent started comes
// to rest, at least once: a restart or a store error can repeat it, so what is
// built on it has to be safe to do twice. The row it writes last says that all
// of it was done.
func (o *Orchestrator) agentTaskSettled(ctx context.Context, s settledAgentTask) error {
	state := model.FollowUpPending
	if s.Archived || s.Known {
		state = model.FollowUpDropped
	}
	news := model.AgentFollowUp{
		TaskID: s.Task, RunID: s.Run, Event: s.Event, ThreadID: s.Thread, ActionID: s.Action, State: state, At: s.At,
	}
	if news.Kind() == model.FollowUpQuestion {
		news.At = time.Now() // a next question comes without a change of status
	}
	t, err := o.st.GetTask(ctx, s.Task)
	if errors.Is(err, store.ErrNotFound) {
		return nil // deleted meanwhile
	}
	if err != nil {
		return err
	}
	reader, _, err := o.ownerReader(ctx, s.Owner, "")
	if err != nil {
		return err
	}
	if s.Known || !reader.reaches(t.ProjectID) {
		news.At = time.Time{} // no activity: the thread's place would tell of the task
	}
	added, err := o.st.AddFollowUp(ctx, news)
	return o.threadChanged(s.Owner, s.Thread, added, err)
}

// --- when a thread hears it -------------------------------------------------------

// followUpCase is a thread that could go on by itself.
type followUpCase struct {
	Owner, Thread string
	// Agent is nil for the built-in one.
	Agent *model.ThreadAgent
	// News is what the turn would tell.
	News []model.AgentFollowUp
	Now  time.Time
}

// followUpHold is why an agent may not go on by itself now.
type followUpHold struct {
	// Reason is a FollowUpHeld… value, which the thread shows; "" is no hold.
	Reason string
	// Since is when what it counts began: the person is told of it once since
	// then.
	Since time.Time
	// Chosen: the person set it so themselves, and is not told of it.
	Chosen bool
}

// mayFollowUp is the one place that says whether an agent may go on without a
// message from the person. Under a hold the news waits, and the person hears
// that only they can end it. Passes run one at a time, so counting and
// starting is one step for all their threads.
func (o *Orchestrator) mayFollowUp(ctx context.Context, c followUpCase) (followUpHold, error) {
	agent := ""
	if c.Agent != nil {
		agent = c.Agent.ID
	}
	day, _, _, _ := spendPeriods(c.Now)
	n, err := o.st.CountFollowUps(ctx, c.Owner, c.Thread, agent, day)
	if err != nil {
		return followUpHold{}, err
	}
	err = o.agentMayGoOn(ctx, c.Owner, agent, n.Day)
	switch {
	case errors.Is(err, ErrAgentPaused):
		return followUpHold{Reason: model.AgentSkipAgentPaused, Chosen: true}, nil
	case errors.Is(err, errNoTurns):
		return followUpHold{Reason: model.FollowUpHeldOff, Chosen: true}, nil
	case err != nil && !errors.Is(err, errTurnsToday):
		return followUpHold{}, err
	case n.InRow >= model.MaxFollowUpsInRow:
		limits, _, err := o.limitsOfAgent(ctx, c.Owner, agent)
		if err != nil {
			return followUpHold{}, err
		}
		if !limits.TurnsUnlimited {
			return followUpHold{Reason: model.FollowUpHeldRow, Since: n.Asked}, nil
		}
		stale, fresh, err := o.st.FollowUpFacts(ctx, c.Thread, c.News)
		if err != nil {
			return followUpHold{}, err
		}
		if stale >= model.MaxFollowUpsInRow && !fresh {
			return followUpHold{Reason: model.FollowUpHeldLoop, Since: n.Asked}, nil
		}
	case err != nil:
		return followUpHold{Reason: model.FollowUpHeldDay, Since: day}, nil
	}
	return followUpHold{}, nil
}

// followUpThread tells one thread the news that waits for it, when it is time.
// It returns in how long to look again, 0 when only a change can move it.
func (o *Orchestrator) followUpThread(ctx context.Context, waiting []store.PendingFollowUp, now time.Time) (time.Duration, error) {
	owner, thread := waiting[0].Owner, waiting[0].ThreadID
	news := make([]model.AgentFollowUp, len(waiting))
	for i, w := range waiting {
		news[i] = w.AgentFollowUp
	}
	reader, allowed, err := o.ownerReader(ctx, owner, "")
	if err != nil {
		return 0, err
	}
	if waiting[0].Archived || !allowed {
		return 0, o.dropFollowUps(ctx, owner, thread, news...)
	}
	ctx = WithSourceReader(ctx, reader)
	agent, err := o.agentOfThread(ctx, owner, thread)
	if errors.Is(err, ErrAgentUnavailable) {
		return 0, o.dropFollowUps(ctx, owner, thread, news...)
	}
	if err != nil {
		return 0, err
	}
	ready, gone, wait, err := o.standingNews(ctx, reader, agent, news, now)
	if err != nil {
		return 0, err
	}
	if err := o.dropFollowUps(ctx, owner, thread, gone...); err != nil || len(ready) == 0 {
		return wait, err
	}
	t := o.timing
	oldest, newest := ready[0].CreatedAt, ready[len(ready)-1].CreatedAt
	due := oldest.Add(t.followUpWait)
	if quiet := newest.Add(t.followUpQuiet); quiet.Before(due) {
		due = quiet
	}
	if after := o.followUpAfter(thread); after.After(due) {
		due = after
	}
	if due.After(now) {
		return due.Sub(now), nil
	}
	o.turns.mu.Lock()
	busy := o.turns.live[thread] != nil
	o.turns.mu.Unlock()
	if busy {
		return 0, nil // its end is a kick
	}
	hold, err := o.mayFollowUp(ctx, followUpCase{Owner: owner, Thread: thread, Agent: agent, News: ready, Now: now})
	if err != nil {
		return 0, err
	}
	if hold.Reason != "" {
		first, err := o.holdFollowUps(ctx, owner, thread, hold)
		if first && !hold.Chosen {
			o.tellAgentWaits(owner, thread, agentWaitsLimit)
		}
		return 0, err
	}
	ready = ready[:min(len(ready), maxNewsTasks)]
	err = o.startFollowUpTurn(ctx, owner, thread, ready)
	if err == nil {
		o.followUpLater(thread, time.Time{})
		return 0, nil
	}
	o.followUpLater(thread, now.Add(t.followUpRetry))
	var paused *PausedError
	held := ""
	switch {
	case errors.Is(err, store.ErrNotFound):
		return 0, nil // deleted, and its news with it
	case errors.Is(err, ErrAgentUnavailable):
		return 0, o.dropFollowUps(ctx, owner, thread, news...)
	case errors.As(err, &paused):
		held = model.AgentSkipPaused
	case errors.Is(err, errTurnLimit):
		held = model.FollowUpHeldUsage
	case budgetReached(err) != "":
		held = budgetReached(err)
	case chatSkip(err) != "":
		held = chatSkip(err)
	default:
		// Every slot is in use, or a message of the person was first.
		o.log.Debug("Agent follow-up: waits", "err", err)
	}
	_, err = o.holdFollowUps(ctx, owner, thread, followUpHold{Reason: held})
	return t.followUpRetry, err
}

func (o *Orchestrator) followUpAfter(thread string) time.Time {
	f := &o.followUps
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.after[thread]
}

func (o *Orchestrator) followUpLater(thread string, until time.Time) {
	f := &o.followUps
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.after, thread)
	if until.IsZero() {
		return
	}
	if f.after == nil {
		f.after = map[string]time.Time{}
	}
	f.after[thread] = until
}

// followUpsResumed lets what was refused go out at once: a pause ended, of the
// server or of an agent.
func (o *Orchestrator) followUpsResumed() {
	f := &o.followUps
	f.mu.Lock()
	f.after = nil
	f.mu.Unlock()
	o.kickFollowUps()
}

// standingNews splits news into what still holds and what is gone: the task
// moved on, was started again from elsewhere or was deleted, or its project is
// out of reach. What cannot be told yet is in neither, and wait says when to
// look again.
func (o *Orchestrator) standingNews(ctx context.Context, reader SourceReader, agent *model.ThreadAgent, news []model.AgentFollowUp, now time.Time) (ready, gone []model.AgentFollowUp, wait time.Duration, err error) {
	ids := make([]string, len(news))
	for i, f := range news {
		ids[i] = f.TaskID
	}
	resting, err := o.restingTasks(ctx, ids...)
	if err != nil {
		return nil, nil, 0, err
	}
	for _, f := range news {
		if kind := f.Kind(); kind == model.FollowUpMerged || kind == model.FollowUpChecks || kind == model.FollowUpBakeOff {
			still := o.mergeStands
			switch kind {
			case model.FollowUpChecks:
				still = o.checksStand
			case model.FollowUpBakeOff:
				still = o.bakeOffStands
			}
			stands, err := still(ctx, reader, agent, f)
			switch {
			case err != nil:
				return nil, nil, 0, err
			case stands:
				ready = append(ready, f)
			default:
				gone = append(gone, f)
			}
			continue
		}
		i := slices.IndexFunc(resting, func(t store.RestingTask) bool { return t.TaskID == f.TaskID })
		if i < 0 {
			// Changing this moment, or moved on: the first is seen again soon.
			task, err := o.st.GetTask(ctx, f.TaskID)
			switch {
			case errors.Is(err, store.ErrNotFound) || err == nil && (task == nil || !rests(*task)):
				gone = append(gone, f)
			case err != nil:
				return nil, nil, 0, err
			default:
				wait = o.timing.followUpRetry
			}
			continue
		}
		t := resting[i]
		event := o.followUpEvent(t, now)
		if t.RunID == f.RunID && event == "" && t.Status == model.TaskNeedsInput {
			wait = o.timing.followUpQuiet
			continue
		}
		if t.RunID != f.RunID || t.Thread != f.ThreadID || event != f.Event {
			gone = append(gone, f)
			continue
		}
		task, err := o.st.GetTask(ctx, f.TaskID)
		if err != nil {
			return nil, nil, 0, err
		}
		if !reader.reaches(task.ProjectID) || !agent.Allows(task.ProjectID) {
			gone = append(gone, f)
			continue
		}
		if t.Status == model.TaskReview && now.Sub(f.CreatedAt) < o.timing.followUpChecks {
			checks, _, err := o.taskChecks(ctx, *task)
			if err != nil {
				return nil, nil, 0, err
			}
			if slices.ContainsFunc(checks, func(c model.CheckRun) bool { return c.Status.Pending() }) {
				wait = o.timing.followUpQuiet
				continue
			}
		}
		ready = append(ready, f)
	}
	return ready, gone, wait, nil
}

// rests reports whether a task has news for its thread.
func rests(t model.Task) bool {
	return t.Status == model.TaskReview || t.Status == model.TaskFailed || t.Status == model.TaskNeedsInput ||
		t.Status == model.TaskDone && t.IsQuestion() && t.Question.Answered
}

func (o *Orchestrator) dropFollowUps(ctx context.Context, owner, thread string, news ...model.AgentFollowUp) error {
	if len(news) == 0 {
		return nil
	}
	return o.threadChanged(owner, thread, true, o.st.DropFollowUps(ctx, news...))
}

// holdFollowUps records why a thread does not go on, "" when it takes only a
// moment. first is set once for a hold.
func (o *Orchestrator) holdFollowUps(ctx context.Context, owner, thread string, hold followUpHold) (first bool, err error) {
	changed, first, err := o.st.HoldFollowUps(ctx, thread, hold.Reason, hold.Since)
	return first, o.threadChanged(owner, thread, changed, err)
}

// --- the turn ---------------------------------------------------------------------

// startFollowUpTurn starts the automatic turn that tells the owner's thread
// news. The reader ctx carries is the owner as they are now.
func (o *Orchestrator) startFollowUpTurn(ctx context.Context, owner, id string, news []model.AgentFollowUp) error {
	part, err := o.taskNews(ctx, news)
	if err != nil {
		return err
	}
	pick := o.chatRunFor(ctx, owner, id) // before the admission lock, as a turn
	paused := o.pausedFor("") != nil     // reserveTurn refuses with that first
	if !paused && pick.err == nil {
		if err := o.checkTurnLimit(ctx, pick.run); err != nil {
			return err
		}
	}
	t := &o.turns
	t.mu.Lock()
	defer t.mu.Unlock()
	v, err := o.st.GetThread(ctx, owner, id)
	if err != nil {
		return err
	}
	if v.Archived || t.live[id] != nil {
		return store.ErrThreadConflict
	}
	agent, err := o.threadAgentPart(ctx, owner, id)
	if err != nil {
		return err
	}
	actions, rests, err := o.earlierTurns(ctx, owner, id, v.Messages, turnTaint{workText: true}) // the titles of its tasks
	if err != nil {
		return err
	}
	if !paused && pick.err == nil {
		if err := o.checkChatBudget(ctx, pick.run, true); err != nil {
			return err
		}
	}
	if err := o.reserveTurn(ctx, pick); err != nil {
		return err
	}
	m, err := o.st.StartFollowUpTurn(ctx, owner, id, newID("followup:"), followUpMessage, news)
	if err != nil {
		o.releaseTurn()
		return err
	}
	input := withTurnPart(withTurnPart(turnInput(v.Messages, m.Content), turnActionsRole, actions), turnNewsRole, part)
	a := &liveTurn{owner: owner, seq: m.Seq, followUp: true, turnTaint: rests, run: pick.run}
	o.launchTurn(ctx, id, a, input, agent, nil, "")
	return nil
}

// taskNewsItem is what an automatic turn is told about one task. It holds only
// what Delta Agent knows itself and never a text of the task's agent: not its
// reply, not why it failed, not what it asks.
type taskNewsItem struct {
	Task    string `json:"task_id,omitempty"`
	Title   string `json:"title"`
	Project string `json:"project,omitempty"`
	Issue   string `json:"issue,omitempty"`
	News    string `json:"news"`
	Status  string `json:"status"`
	Waits   string `json:"waits_for,omitempty"`
	// Limit is the usage limit that stopped it (limitStop).
	Limit   string `json:"usage_limit,omitempty"`
	Model   string `json:"model,omitempty"`
	Minutes int    `json:"minutes,omitempty"`
	Files   *int   `json:"changed_files,omitempty"`
	// Commit is what the task of a question read.
	Commit string `json:"read_commit,omitempty"`
	// Checks counts the project's checks of this task by how they ended.
	Checks *taskNewsChecks `json:"checks,omitempty"`
	// Ran are the checks that the agent ran, each with how it ended.
	Ran []checkOutcome `json:"checks_you_ran,omitempty"`
	// Request is the merged one, as the Git host tells of it. Its title and
	// its own branch are left out: an agent wrote them.
	Request *taskNewsRequest `json:"request,omitempty"`
	// BakeOff is the bake-off the news is about, in place of one task.
	BakeOff *taskNewsBakeOff `json:"bake_off,omitempty"`
}

type taskNewsBakeOff struct {
	ID         string              `json:"bake_off_id"`
	Screen     string              `json:"screen"`
	Contenders []taskNewsContender `json:"contenders"`
}

type taskNewsContender struct {
	Task   string `json:"task_id"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

type taskNewsRequest struct {
	URL    string `json:"url"`
	Number int    `json:"number"`
	Into   string `json:"merged_into"`
	At     string `json:"merged_at,omitempty"`
}

type taskNewsChecks struct {
	Passed int `json:"passed"`
	Failed int `json:"failed"`
	Other  int `json:"not_finished,omitempty"`
}

// taskNews is news as the thread's agent reads it. It marks what a usage limit
// stopped (model.AgentFollowUp.Limited).
func (o *Orchestrator) taskNews(ctx context.Context, news []model.AgentFollowUp) (string, error) {
	// Counting changed files asks git. All of it has the time one handback has.
	files, cancel := context.WithTimeout(ctx, handbackDiffTimeout)
	defer cancel()
	var items []taskNewsItem
	for i, f := range news {
		task, err := o.st.GetTask(ctx, f.TaskID)
		if err != nil {
			return "", err
		}
		mask, err := o.maskerForWrite(ctx, task.ProjectID)
		if err != nil {
			return "", err
		}
		item := taskNewsItem{
			Task: task.ID, Title: truncate(mask.Mask(task.Title), 200), Status: string(task.Status), Model: task.AgentModel,
			News: map[string]string{
				model.FollowUpReview: "it finished its turn and waits for the person's review", model.FollowUpFailed: "it failed",
				model.FollowUpQuestion: "it waits for an answer", model.FollowUpStuck: "it waits for the person",
				model.FollowUpAnswered: "it answered the question and changed nothing; the person reads the answer on its card",
				model.FollowUpLimit:    "a usage limit had stopped it",
				model.FollowUpMerged:   "its merge or pull request was merged on the Git host",
				model.FollowUpChecks:   "the checks that you ran for it are finished",
				model.FollowUpBakeOff:  "every contender of the bake-off has finished, so it can be compared",
			}[f.Kind()],
		}
		if task.IsQuestion() {
			item.Commit = shortCommit(task.Question.Commit)
			if f.Kind() == model.FollowUpReview {
				item.News = "it stopped, and Delta Agent did not close the question: " + questionHeldWords(task.Question.Held)
			}
		}
		if project, err := o.getProject(ctx, task.ProjectID); err == nil {
			item.Project = project.Name
		}
		if ref := o.issueRef(ctx, task.IssueID); ref != nil {
			item.Issue = ref.Identifier
		}
		if task.Status == model.TaskNeedsInput {
			item.Waits = o.taskWaitsFor(task.ID).kind
		}
		if f.Kind() == model.FollowUpMerged {
			// The rest is about a turn that ended, and this is no such news.
			if m := task.MergeFollow; m != nil && m.Merge != nil {
				item.Request = &taskNewsRequest{URL: m.Merge.URL, Number: m.Merge.Number, Into: truncate(mask.Mask(m.Merge.Target), 200)}
				if at := m.Merge.MergedAt; !at.IsZero() {
					item.Request.At = toolTime(at)
				}
			}
			items = append(items, item)
			continue
		}
		if f.Kind() == model.FollowUpBakeOff {
			if err := o.bakeOffNews(ctx, &item, task.BakeOffID, mask); err != nil {
				return "", err
			}
			items = append(items, item)
			continue
		}
		if f.Kind() == model.FollowUpChecks {
			ran, err := o.st.ActionCheckRuns(ctx, f.ActionID)
			if err != nil {
				return "", err
			}
			for _, r := range ran {
				item.Ran = append(item.Ran, checkOutcomeOf(r, mask))
			}
			items = append(items, item)
			continue
		}
		run, err := o.st.GetRun(ctx, f.RunID)
		if err != nil {
			run = nil
		}
		if stop := o.limitStop(ctx, *task, run); stop != nil {
			item.News = "its subscription reached its usage limit, so it stopped before it was finished"
			item.Waits, item.Limit = waitsLimit, limitWords(stop)
			news[i].Limited = true
		}
		if run != nil && !run.StartedAt.IsZero() {
			end := task.UpdatedAt
			if run.EndedAt != nil {
				end = *run.EndedAt
			}
			item.Minutes = max(0, int(end.Sub(run.StartedAt).Round(time.Minute)/time.Minute))
		}
		if task.Status == model.TaskReview && !task.IsQuestion() {
			if n, ok := o.countChangedFiles(files, task.ID); ok {
				item.Files = &n
			}
			checks, _, err := o.taskChecks(ctx, *task)
			if err != nil {
				return "", err
			}
			if len(checks) > 0 {
				item.Checks = &taskNewsChecks{}
			}
			for _, c := range checks {
				switch {
				case c.Status == model.CheckPassed:
					item.Checks.Passed++
				case c.Status.Failing():
					item.Checks.Failed++
				default:
					item.Checks.Other++
				}
			}
		}
		items = append(items, item)
	}
	b, err := json.Marshal(items)
	return string(b), err
}

// bakeOffNews turns item, which is about one contender, into the news of the
// whole bake-off: how each contender ended, and nothing its agent wrote.
func (o *Orchestrator) bakeOffNews(ctx context.Context, item *taskNewsItem, id string, mask *secretMasker) error {
	b, err := o.st.GetBakeOff(ctx, id)
	if err != nil {
		return err
	}
	progress, _, err := o.bakeOffStanding(ctx, *b)
	if err != nil {
		return err
	}
	news := &taskNewsBakeOff{ID: b.ID, Screen: bakeOffPath(b.ID)}
	for _, c := range progress.Contenders {
		news.Contenders = append(news.Contenders, taskNewsContender{
			Task: c.TaskID, Name: mask.Mask(c.Label), Status: nonEmpty(string(c.Status), "deleted"),
		})
	}
	item.Task, item.Status, item.Model, item.Waits = "", string(progress.State), "", ""
	item.Title, item.BakeOff = truncate(mask.Mask(b.Title), 200), news
	return nil
}

// countChangedFiles is how many files a task changed, as taskChangedFiles
// counts them. It is false when that cannot be told now.
func (o *Orchestrator) countChangedFiles(ctx context.Context, taskID string) (int, bool) {
	diff, err := o.TaskDiff(ctx, taskID)
	if err != nil || diff == nil {
		return 0, false
	}
	n := 0
	for _, f := range diff.Files {
		if diff.Mode != model.DiffModeSnapshot || !diff.Attributed || f.Touched {
			n++
		}
	}
	return n, true
}

// What a task waits for, as an agent is told.
const (
	waitsQuestion   = "question"
	waitsPermission = "permission"
	waitsSpend      = "spend_limit"
	waitsPerson     = "person"
	// waitsLimit: a usage limit stopped it, in whatever status it is
	// (limitStop).
	waitsLimit = "usage_limit"
)

// taskWaits is what a live task waits for. question and dialog are set for an
// ordinary question only (prompt.Question).
type taskWaits struct {
	kind     string
	question *prompt.OrdinaryQuestion
	dialog   *model.Dialog
	// request is the dialog of a permission request, with its RequestID.
	request *model.Dialog
	run     string
}

func (o *Orchestrator) taskWaitsFor(taskID string) taskWaits {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar := o.active[taskID]
	switch {
	case ar == nil:
		return taskWaits{kind: waitsPerson}
	case ar.spend.paused:
		return taskWaits{kind: waitsSpend}
	case ar.dialog != nil && ar.dialog.Request != nil:
		d := *ar.dialog
		d.RequestID = ar.askedLocked()
		return taskWaits{kind: waitsPermission, request: &d, run: ar.run.ID}
	}
	if q := prompt.Question(ar.run.AgentKind, ar.dialog); q != nil {
		d := *ar.dialog
		return taskWaits{kind: waitsQuestion, question: q, dialog: &d}
	}
	return taskWaits{kind: waitsPerson}
}

// --- what the person sees and hears -----------------------------------------------

// DescribeThreadFollowUps marks the automatic turns of a thread with the tasks
// they were about, where the reader still reaches those, and says what waits.
// It uses the actions DescribeThreadActions put on the view, and the starts
// DescribeThreadPlans moved from there to the items of a plan.
func (o *Orchestrator) DescribeThreadFollowUps(ctx context.Context, owner string, view *model.AgentThreadView) error {
	news, turns, err := o.st.ThreadFollowUps(ctx, owner, view.ID)
	if err != nil || len(news) == 0 && len(turns) == 0 {
		return err
	}
	refs := map[string]model.AgentTaskRef{}
	note := func(a model.AgentAction) {
		for _, t := range a.Tasks {
			refs[t.ID] = t
		}
	}
	for _, m := range view.Messages {
		for _, a := range m.Actions {
			note(a)
		}
		for _, plan := range m.Plans {
			for _, item := range plan.Items {
				if item.Start != nil {
					note(*item.Start)
				}
			}
		}
	}
	about := map[int64][]model.TaskNews{}
	waiting := model.ThreadFollowUp{}
	for _, f := range news {
		switch f.State {
		case model.FollowUpPending:
			waiting.Waiting++
			waiting.Held = nonEmpty(waiting.Held, f.Held)
		case model.FollowUpSent:
			if ref, ok := refs[f.TaskID]; ok {
				about[f.Turn] = append(about[f.Turn], model.TaskNews{AgentTaskRef: ref, Event: f.Kind()})
			}
		}
	}
	for i := range view.Messages {
		if m := &view.Messages[i]; m.Role == "user" && turns[m.Seq] {
			m.FollowUp = &model.TurnFollowUp{Tasks: about[m.Seq]}
		}
	}
	if waiting.Waiting > 0 {
		view.FollowUp = &waiting
	}
	return nil
}

// announceFollowUps tells the owner about each automatic turn that ended with
// a change or a plan they have to approve, once, when their list says so too
// (threadNeeds). An answer that waits is left out: Work tells them that the
// task asks something.
func (o *Orchestrator) announceFollowUps(ctx context.Context) {
	ended, err := o.st.TakeEndedFollowUps(ctx, answerTaskName)
	if err != nil {
		o.followUpProblem(ctx, "ended turns", err)
		return
	}
	for _, e := range ended {
		// With every reason on, watchWaiting tells this one.
		if e.Waiting == 0 || o.conf().Notifications.AgentWaitingEveryReason {
			continue
		}
		waits, err := o.threadWaitsFor(ctx, e.Owner, e.ThreadID, model.NeedsApproval, model.NeedsPlan)
		if err != nil {
			o.followUpProblem(ctx, "what an ended turn waits for", err)
			waits = true // it is told once: better for nothing than not at all
		}
		if waits {
			o.tellAgentWaits(e.Owner, e.ThreadID, agentWaitsApproval)
		}
	}
}

// Why a thread waits for its owner.
const (
	agentWaitsApproval = "approval"
	agentWaitsLimit    = "limit"
	agentWaitsFinish   = "finish"
)

type genericAgentWaiting struct {
	Event    string    `json:"event"`
	ThreadID string    `json:"thread_id"`
	Reason   string    `json:"reason"`
	URL      string    `json:"url"`
	At       time.Time `json:"at"`
}

// tellAgentWaits sends one agent_waiting notification: to the owner's open
// tabs and the channels a private thread may use. It names no thread, task or
// project.
func (o *Orchestrator) tellAgentWaits(owner, thread, why string) {
	o.bus.Publish(events.Event{Type: events.AgentWaiting, ThreadID: thread, ThreadOwner: owner})
	line := "Something waits for you. Open the thread."
	switch why {
	case agentWaitsApproval:
		line = "Something waits for your approval. Open the thread to decide."
	case agentWaitsLimit:
		line = "It went on by itself as often as it may. Open the thread to go on."
	case agentWaitsFinish:
		line = "It could not finish a task by itself. Open the thread to decide."
	}
	// The query makes the app go to what waits, as opening it from the list does.
	path := "/agent/" + thread + "?waiting=1"
	g := genericAgentWaiting{Event: config.WebhookEventAgentWaiting, ThreadID: thread, Reason: why, URL: o.publicBaseURL() + path, At: time.Now().UTC()}
	o.webhookThread(config.WebhookEventAgentWaiting, outbound{
		notice: notice{
			Event: config.WebhookEventAgentWaiting, Title: "An Agent thread waits for you", Lines: []string{line},
			Link: g.URL, Path: path, Summary: line, Tag: "agent-waiting-" + thread,
		},
		generic: g,
		private: owner,
	})
}
