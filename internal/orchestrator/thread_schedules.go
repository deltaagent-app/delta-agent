package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
	"deltaagent.app/delta-agent/internal/userauth"
)

// Schedules of private Agent threads: a question its owner has
// asked again on a calendar. A schedule belongs to the thread and its owner,
// never to a project. Each run is an isolated turn of that thread
// (executeTurn): it creates no task, does in Work only what its agent's
// level allows without asking (thread_actions.go; a report does nothing
// there), holds a concurrency slot, honours the pause and the usage limits, reads the
// thread's Work sources with the access its owner has at that moment, and
// researches the web while the thread's switch is on.
//
// Every occurrence ends in the thread, as an answer or as a failed turn
// that says why it did not run. None is retried: a run that failed waits
// for the next occurrence, and AgentScheduleMaxFailures in a row switch the
// schedule off. Only a run that could not start because the thread or every
// slot was busy is tried again, for agentScheduleWait.
const (
	// MaxAgentSchedules is the most schedules one person has.
	MaxAgentSchedules   = 20
	maxScheduleQuestion = 8 << 10
	// maxAgentScheduleTimes is the most times of day of one schedule.
	maxAgentScheduleTimes = 6
	agentScheduleWait     = 15 * time.Minute
	// maxNotifyAnswer bounds the answer in an opted-in notification.
	maxNotifyAnswer = 1500
)

// scheduledTurn is what a schedule's live turn settles with.
type scheduledTurn struct {
	report bool
	// reportID is the report it writes its next revision to, "" for a new
	// one.
	reportID string
	basis    model.ReportBasis
	// due is set when the schedule started it, not a person who ran it now.
	due bool
}

// writes reports whether the turn is about to write a revision of
// reportID: nothing else may start on it meanwhile.
func (a *liveTurn) writes(reportID string) bool {
	return a != nil && a.scheduled != nil && a.scheduled.report && a.scheduled.reportID == reportID
}

// AgentScheduleInput is POST and PATCH of a thread's schedule; PATCH keeps
// what is absent.
type AgentScheduleInput struct {
	Question *string `json:"question"`
	// Output is report (the default) or reply.
	Output *string `json:"output"`
	// Weekdays ("mon".."sun", empty for every day) and Times ("HH:MM") are
	// local to Timezone, the person's own without one.
	Weekdays *[]string `json:"weekdays"`
	Times    *[]string `json:"times"`
	Timezone *string   `json:"timezone"`
	// MissedRun is run_once (the default) or skip.
	MissedRun  *string `json:"missed_run"`
	Enabled    *bool   `json:"enabled"`
	Notify     *bool   `json:"notify"`
	NotifyText *bool   `json:"notify_text"`
}

// agentCadence is a schedule's calendar as the Work schedules' rules read
// it.
func agentCadence(s model.AgentSchedule) model.Schedule {
	c := model.Schedule{Kind: model.ScheduleCalendar, Weekdays: s.Weekdays, Times: s.Times, Timezone: s.Timezone, MissedRun: s.MissedRun}
	if !s.NextRunAt.IsZero() {
		c.NextRunAt = &s.NextRunAt
	}
	return c
}

// applyAgentSchedule sets what in names on s, checks the whole and decides
// the next run: a new calendar starts from now, and one switched on again
// never runs what it missed while off.
func applyAgentSchedule(s *model.AgentSchedule, in AgentScheduleInput, now time.Time) error {
	before := *s
	set(&s.Question, in.Question)
	set(&s.Output, in.Output)
	set(&s.Weekdays, in.Weekdays)
	set(&s.Times, in.Times)
	set(&s.Timezone, in.Timezone)
	set(&s.MissedRun, in.MissedRun)
	set(&s.Enabled, in.Enabled)
	set(&s.Notify, in.Notify)
	set(&s.NotifyText, in.NotifyText)
	s.Question = strings.TrimSpace(s.Question)
	if s.Question == "" || len(s.Question) > maxScheduleQuestion {
		return fmt.Errorf("%w: question must be 1 to %d bytes", ErrInvalid, maxScheduleQuestion)
	}
	if s.Output != model.AgentScheduleReply && s.Output != model.AgentScheduleReport {
		return fmt.Errorf("%w: output must be %q or %q", ErrInvalid, model.AgentScheduleReply, model.AgentScheduleReport)
	}
	cadence := agentCadence(*s)
	if err := normalizeScheduleCadence(&cadence); err != nil {
		return err
	}
	if len(cadence.Times) > maxAgentScheduleTimes {
		return fmt.Errorf("%w: a schedule takes at most %d times of day", ErrInvalid, maxAgentScheduleTimes)
	}
	s.Weekdays, s.Times, s.Timezone, s.MissedRun = cadence.Weekdays, cadence.Times, cadence.Timezone, cadence.MissedRun
	resumed := s.Enabled && !before.Enabled
	if resumed {
		s.Failures = 0
	}
	if s.NextRunAt.IsZero() || scheduleCadenceChanged(agentCadence(before), cadence) || (resumed && !s.NextRunAt.After(now)) {
		next, err := scheduleFirstRun(cadence, now)
		if err != nil {
			return err
		}
		s.NextRunAt = next
	}
	return nil
}

func set[T any](to *T, from *T) {
	if from != nil {
		*to = *from
	}
}

// ListAgentSchedules returns the owner's schedules in one thread, or in all
// their threads for "".
func (o *Orchestrator) ListAgentSchedules(ctx context.Context, owner, id string) ([]model.AgentSchedule, error) {
	return o.st.ListAgentSchedules(ctx, owner, id)
}

// CreateAgentSchedule adds a schedule to the owner's thread. Without a
// timezone it takes the person's (the source reader's), else the server's.
func (o *Orchestrator) CreateAgentSchedule(ctx context.Context, owner, id string, in AgentScheduleInput) (*model.AgentSchedule, error) {
	s := model.AgentSchedule{
		Output: model.AgentScheduleReport, Timezone: sourceReaderFrom(ctx).Zone,
		MissedRun: model.ScheduleMissedRunOnce, Enabled: true, Notify: true,
	}
	if err := applyAgentSchedule(&s, in, time.Now().UTC()); err != nil {
		return nil, err
	}
	if err := o.checkThreadOpen(ctx, owner, id); err != nil {
		return nil, err
	}
	out, err := o.st.CreateAgentSchedule(ctx, owner, id, s, MaxAgentSchedules)
	if errors.Is(err, store.ErrSchedulesFull) {
		return nil, conflict("you have %d schedules, the most there can be: delete one first", MaxAgentSchedules)
	}
	if err = o.threadChanged(owner, id, true, err); err != nil {
		return nil, err
	}
	return out, nil
}

// UpdateAgentSchedule changes, pauses or resumes one of the owner's
// schedules. In a read-only thread it can only be paused.
func (o *Orchestrator) UpdateAgentSchedule(ctx context.Context, owner, id, scheduleID string, in AgentScheduleInput) (*model.AgentSchedule, error) {
	if in == (AgentScheduleInput{}) {
		return nil, fmt.Errorf("%w: name at least one field to change", ErrInvalid)
	}
	if in != (AgentScheduleInput{Enabled: in.Enabled}) || *in.Enabled {
		if err := o.checkThreadOpen(ctx, owner, id); err != nil {
			return nil, err
		}
	}
	out, err := o.st.UpdateAgentSchedule(ctx, owner, id, scheduleID, func(s *model.AgentSchedule) error {
		return applyAgentSchedule(s, in, time.Now().UTC())
	})
	if err = o.threadChanged(owner, id, true, err); err != nil {
		return nil, err
	}
	return out, nil
}

// DeleteAgentSchedule removes one of the owner's schedules. What it wrote
// stays in the thread, and a run under way finishes.
func (o *Orchestrator) DeleteAgentSchedule(ctx context.Context, owner, id, scheduleID string) error {
	return o.threadChanged(owner, id, true, o.st.DeleteAgentSchedule(ctx, owner, id, scheduleID))
}

// RunAgentSchedule runs one of the owner's schedules now, without moving
// its next run. Unlike a due run it is refused at once while the server is
// paused, a turn is running in the thread or every slot is in use.
func (o *Orchestrator) RunAgentSchedule(ctx context.Context, owner, id, scheduleID string) (*model.AgentSchedule, error) {
	s, err := o.st.GetAgentSchedule(ctx, owner, id, scheduleID)
	if err != nil {
		return nil, err
	}
	if err := o.startScheduledTurn(ctx, owner, *s, store.ScheduledRun{ScheduleID: s.ID}); err != nil {
		return nil, reportErr(o.threadChanged(owner, id, false, err))
	}
	return o.st.GetAgentSchedule(ctx, owner, id, scheduleID)
}

// startScheduledTurn starts a run of s as a turn of its thread. The reader
// ctx carries decides which projects it may read.
func (o *Orchestrator) startScheduledTurn(ctx context.Context, owner string, s model.AgentSchedule, run store.ScheduledRun) error {
	id := s.ThreadID
	pick := o.chatRunFor(ctx, owner, id) // before the admission lock, as a turn
	sources := o.prepareThreadSources(ctx, owner, id)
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
	files, err := o.threadTurnFiles(ctx, owner, id)
	if err != nil {
		return err
	}
	agent, err := o.threadAgentPart(ctx, owner, id)
	if err != nil {
		return err
	}
	st := &scheduledTurn{report: s.Output == model.AgentScheduleReport, due: !run.Due.IsZero()}
	rests, actions := turnTaint{untrusted: files != "", workText: sources != nil}, ""
	if !st.report { // a report is sent nothing of the thread
		if actions, rests, err = o.earlierTurns(ctx, owner, id, v.Messages, rests); err != nil {
			return err
		}
	}
	if st.report {
		// Checked before the model is asked: an answer nothing can hold
		// would only cost.
		var busy bool
		if st.reportID, busy, err = o.st.ScheduleReportRoom(ctx, owner, id, s.ID, MaxThreadReports, maxReportRevisions); err != nil {
			return err
		}
		if busy {
			return store.ErrReportBusy
		}
		if st.basis.Files, err = basisFiles(files); err != nil {
			return err
		}
		if sources != nil {
			st.basis.Work = []*model.TurnSources{sources.record}
		}
	}
	if pick.err == nil {
		if err := o.checkChatBudget(ctx, pick.run, st.due); err != nil {
			return err
		}
	}
	if err := o.reserveTurn(ctx, pick); err != nil {
		return err
	}
	m, err := o.st.StartScheduledTurn(ctx, owner, id, newID("schedule:"), run)
	if err != nil {
		o.releaseTurn()
		return err
	}
	input := turnInput(v.Messages, m.Content)
	asked := input
	if st.report {
		// The report stands on its own: the thread's earlier answers, last
		// week's report among them, are not part of it.
		input = []turnText{{"user", m.Content + "\n\nAnswer as a report for me to keep, review and share. " + reportFormat}}
		asked = []turnText{{"user", m.Content}}
	}
	a := &liveTurn{owner: owner, seq: m.Seq, scheduled: st, turnTaint: rests, run: pick.run}
	if v.Research {
		a.asked = asked
	}
	o.launchTurn(ctx, id, a, withTurnPart(input, turnActionsRole, actions), agent, sources, files)
	return nil
}

// saveScheduledReport settles a report run with its answer: the revision,
// and its summary as the turn's reply. It returns why the answer could not
// be saved, for the turn to fail with.
func (o *Orchestrator) saveScheduledReport(ctx context.Context, id string, a *liveTurn, reply string, rec store.TurnRecord) string {
	title, sections, ok := parseReport(reply)
	if !ok {
		return "unreadable"
	}
	if title == "" {
		title = "Scheduled report"
	}
	summary := title
	for _, s := range sections {
		if s.Key == model.ReportSummary && strings.TrimSpace(s.Body) != "" {
			summary = strings.TrimSpace(s.Body)
		}
	}
	changed, err := o.st.SettleScheduledReport(ctx, a.owner, id, a.seq, summary, rec, store.ScheduledReport{
		Title: title, Sections: sections, Basis: a.scheduled.basis,
		Limit: MaxThreadReports, Revisions: maxReportRevisions, MaxBytes: maxReportBytes,
	})
	switch err = o.threadChanged(a.owner, id, changed, err); {
	case err == nil, errors.Is(err, store.ErrNotFound):
		return ""
	case errors.Is(err, store.ErrReportsFull):
		return model.AgentSkipReportsFull
	case errors.Is(err, store.ErrReportTooLong):
		return "too_long"
	}
	o.log.Error("save scheduled Agent report", "err", err)
	return "interrupted"
}

// runDueAgentSchedules starts or skips every due Agent schedule, then
// announces the runs that ended. Only scheduleLoop calls it, but a second
// pass at the same time is safe: the store moves an occurrence once.
func (o *Orchestrator) runDueAgentSchedules(ctx context.Context) {
	if ctx.Err() != nil || o.isClosed() || o.st == nil {
		return
	}
	due, err := o.st.DueAgentSchedules(ctx, time.Now().UTC())
	if err != nil {
		if ctx.Err() == nil && !o.isClosed() {
			o.log.Warn("Agent schedule: due schedules", "err", err)
		}
		return
	}
	waiting := map[string]time.Time{}
	for _, d := range due {
		if ctx.Err() != nil || o.isClosed() {
			return
		}
		if since, ok := o.runAgentSchedule(ctx, d); ok {
			waiting[d.ID] = since
		}
	}
	o.agentWaitMu.Lock()
	o.agentWaiting = waiting
	o.agentWaitMu.Unlock()
	o.announceScheduledTurns(ctx)
}

// runAgentSchedule handles one due schedule. It reports since when the
// occurrence has waited when it could not start yet and stays due.
func (o *Orchestrator) runAgentSchedule(ctx context.Context, d store.DueAgentSchedule) (time.Time, bool) {
	now := time.Now().UTC()
	log := o.log.With("schedule", d.ID)
	acct, err := accountDue(agentCadence(d.AgentSchedule), now)
	if err != nil {
		// Only a hand-edited row gets here. Look again in an hour.
		log.Warn("Agent schedule: cadence", "err", err)
		acct.next = now.Add(time.Hour)
	}
	if err != nil || d.ThreadArchived {
		if err := o.st.AdvanceAgentSchedule(ctx, d.ID, d.NextRunAt, acct.next); err != nil && !errors.Is(err, store.ErrScheduleMoved) {
			log.Warn("Agent schedule: advance", "err", err)
		}
		return time.Time{}, false
	}
	// The run is for the newest occurrence; the others it stands for were
	// missed.
	run := store.ScheduledRun{ScheduleID: d.ID, Due: acct.latest, Next: acct.next, Was: d.NextRunAt, Missed: acct.missed}
	if !acct.onTime && run.Missed > 0 {
		run.Missed--
	}

	o.agentWaitMu.Lock()
	since, waited := o.agentWaiting[d.ID]
	o.agentWaitMu.Unlock()
	if !waited {
		since = now
	}
	reader, allowed, err := o.ownerReader(ctx, d.Owner, d.Timezone)
	agentPaused := false
	if err == nil {
		agentPaused, err = o.st.ThreadAgentPaused(ctx, d.Owner, d.ThreadID)
	}
	switch {
	case err != nil:
		log.Warn("Agent schedule: read owner", "err", err)
		return since, true
	case o.pausedFor("") != nil:
		run.Skip = model.AgentSkipPaused
	case !allowed:
		run.Skip = model.AgentSkipAccount
	case !acct.onTime && !waited && d.MissedRun == model.ScheduleMissedSkip:
		run.Skip = model.AgentSkipMissed
	case agentPaused:
		run.Skip = model.AgentSkipAgentPaused
	default:
		err := o.startScheduledTurn(WithSourceReader(ctx, reader), d.Owner, d.AgentSchedule, run)
		var paused *PausedError
		switch {
		case err == nil, errors.Is(err, store.ErrScheduleMoved), errors.Is(err, store.ErrNotFound):
			return time.Time{}, false
		case errors.As(err, &paused):
			run.Skip = model.AgentSkipPaused
		case errors.Is(err, store.ErrReportsFull):
			run.Skip = model.AgentSkipReportsFull
		case chatSkip(err) != "":
			run.Skip = chatSkip(err)
		case budgetReached(err) != "":
			run.Skip = budgetReached(err)
		case errors.Is(err, ErrAgentUnavailable):
			run.Skip = model.AgentSkipAgent
		case now.Sub(since) < agentScheduleWait:
			log.Debug("Agent schedule: waits", "err", err)
			return since, true
		default:
			log.Warn("Agent schedule: could not start in time", "err", err)
			run.Skip = model.AgentSkipBusy
		}
	}
	_, err = o.st.StartScheduledTurn(ctx, d.Owner, d.ThreadID, newID("schedule:"), run)
	switch {
	case errors.Is(err, store.ErrThreadConflict):
		// A turn is running: the skip is written once it ended.
		return since, true
	case errors.Is(err, store.ErrScheduleMoved), errors.Is(err, store.ErrNotFound):
		return time.Time{}, false
	case err != nil:
		log.Warn("Agent schedule: record skip", "reason", run.Skip, "err", err)
		return since, true
	}
	log.Debug("Agent schedule: occurrence skipped", "reason", run.Skip)
	o.threadChanged(d.Owner, d.ThreadID, true, nil)
	return time.Time{}, false
}

// ownerReader is a thread owner as Work sources see them now, read from
// their account as a request of theirs would be. It is false when they may
// not ask the Agent: the account is disabled or below operator. The
// operator token reads every project. Days are cut in the account's
// timezone, else in zone.
func (o *Orchestrator) ownerReader(ctx context.Context, owner, zone string) (SourceReader, bool, error) {
	if owner == model.ActorOperator {
		all := func(string) bool { return true }
		r := SourceReader{Reaches: all, Writes: all, CreatesProjects: true, ChangesChecks: true, ChangesProjects: true, DeletesWork: true, Administers: true, Zone: zone}
		n, _, err := o.st.CountUsers(ctx)
		if n > 0 {
			r.Actor = model.Actor{ID: model.ActorOperator, Name: model.OperatorActorName}
		}
		return r, true, err
	}
	u, err := o.st.GetUser(ctx, owner)
	if errors.Is(err, store.ErrNotFound) {
		return SourceReader{}, false, nil
	}
	if err != nil {
		return SourceReader{}, false, err
	}
	if u.Disabled() || userauth.RoleRank(u.Role) < userauth.RoleRank(userauth.RoleOperator) {
		return SourceReader{}, false, nil
	}
	if u.Timezone != "" {
		zone = u.Timezone
	}
	return SourceReader{
		Reaches: func(project string) bool { _, ok := AccountProjectRole(u.User, project); return ok },
		Writes:  func(project string) bool { return accountWrites(u.User, project) },
		Actor:   actorOf(u.User),
		Caller:  AccountCaller(u.User),
		// As POST /api/projects asks; an admin is never limited to some projects.
		CreatesProjects: u.Role == userauth.RoleAdmin,
		// As POST /api/checks asks.
		ChangesChecks: u.Role == userauth.RoleAdmin,
		// As PATCH /api/projects/{id} asks.
		ChangesProjects: u.Role == userauth.RoleAdmin,
		// As POST /api/secrets and /api/connections ask.
		Administers: u.Role == userauth.RoleAdmin,
		// As DELETE /api/tasks/{id} and /api/issues/{id} ask: an operator, as above.
		DeletesWork: true,
		Person:      Person{UserID: u.ID, Admin: u.Role == userauth.RoleAdmin},
		Zone:        zone,
	}, true, nil
}

// --- telling the owner ---------------------------------------------------------

// announceScheduledTurns tells the owner about each scheduled turn that
// ended, once: their open tabs and the notification channels. One they
// stopped themselves is no news.
func (o *Orchestrator) announceScheduledTurns(ctx context.Context) {
	ended, err := o.st.TakeEndedScheduledTurns(ctx)
	if err != nil {
		if ctx.Err() == nil && !o.isClosed() {
			o.log.Warn("Agent schedule: ended runs", "err", err)
		}
		return
	}
	for _, e := range ended {
		if !e.Notify || e.State == model.TurnCancelled {
			continue
		}
		o.bus.Publish(events.Event{Type: events.AgentScheduleRun, ThreadID: e.ThreadID, ThreadOwner: e.Owner, Seq: e.Turn})
		o.webhookScheduledTurn(e)
	}
}

// webhookScheduledTurn sends one agent_schedule notification.
func (o *Orchestrator) webhookScheduledTurn(e store.EndedScheduledTurn) {
	o.webhookThread(config.WebhookEventAgentSchedule, o.scheduledTurnOutbound(e))
}

// webhookThread sends one notification about a private thread. A personal
// push device takes it only when it is the owner's; a shared channel limited
// to some projects never does, as a private thread has none.
func (o *Orchestrator) webhookThread(event string, msg outbound) {
	var chans []notifyChannel
	for _, c := range o.channelsFor(event) {
		if c.owner != "" || len(c.Projects) == 0 {
			chans = append(chans, c)
		}
	}
	if len(chans) == 0 || !o.hooks.begin() {
		return
	}
	go func() {
		defer o.hooks.done()
		ctx, cancel := context.WithTimeout(o.schedCtx, webhookStoreTimeout)
		defer cancel()
		o.dispatch(ctx, event, "", &model.Task{Title: msg.notice.Title}, chans, msg, true)
	}()
}

type genericScheduledTurn struct {
	Event    string `json:"event"`
	Schedule struct {
		ThreadID string     `json:"thread_id"`
		Turn     int64      `json:"turn"`
		Output   string     `json:"output"`
		State    string     `json:"state"`
		Failure  string     `json:"failure,omitempty"`
		DueAt    *time.Time `json:"due_at,omitempty"`
		// Stopped is set when this failure switched the schedule off.
		Stopped bool `json:"stopped,omitempty"`
		// Text is the answer, only when the person put it in.
		Text string `json:"text,omitempty"`
	} `json:"schedule"`
	URL string    `json:"url"`
	At  time.Time `json:"at"`
}

// scheduledTurnOutbound words a run that ended. It never carries the
// question, the thread's title or a project: only what happened and where
// to read it. The answer joins it when the person opted in.
func (o *Orchestrator) scheduledTurnOutbound(e store.EndedScheduledTurn) outbound {
	path := "/agent/" + e.ThreadID
	title, line := scheduledTurnText(e)
	lines := []string{line}
	if e.Stopped {
		lines = append(lines, fmt.Sprintf("%d runs failed in a row, so the schedule is off. Resume it in the thread.", model.AgentScheduleMaxFailures))
	}
	summary := strings.Join(lines, " ")
	g := genericScheduledTurn{Event: config.WebhookEventAgentSchedule, URL: o.publicBaseURL() + path, At: time.Now().UTC()}
	g.Schedule.ThreadID, g.Schedule.Turn, g.Schedule.Output = e.ThreadID, e.Turn, e.Output
	g.Schedule.State, g.Schedule.Failure, g.Schedule.DueAt, g.Schedule.Stopped = e.State, e.Failure, e.DueAt, e.Stopped
	if e.NotifyText && e.Answer != "" {
		text := clip(e.Answer, maxNotifyAnswer)
		lines, summary, g.Schedule.Text = append(lines, text), text, text
	}
	return outbound{
		notice: notice{
			Event: config.WebhookEventAgentSchedule, Title: title, Lines: lines,
			Link: g.URL, Path: path, Summary: summary, Tag: e.ScheduleID,
		},
		generic: g,
		private: e.Owner,
	}
}

// scheduledTurnText is the headline and the line under it.
func scheduledTurnText(e store.EndedScheduledTurn) (string, string) {
	if e.State == model.TurnCompleted {
		if e.Output == model.AgentScheduleReport {
			return "Your scheduled report is ready", "Open the thread to read it."
		}
		return "Your scheduled question has an answer", "Open the thread to read it."
	}
	const skipped, failed = "A scheduled Agent run was skipped", "A scheduled Agent run failed"
	switch e.Failure {
	case model.AgentSkipPaused:
		return skipped, "The server was paused."
	case model.AgentSkipAgentPaused:
		return skipped, "You paused the thread's agent. Resume it in its settings."
	case model.AgentSkipMissed:
		return skipped, "The server was not running when it was due."
	case model.AgentSkipBusy:
		return skipped, "No slot came free in time."
	case model.AgentSkipAccount:
		return skipped, "The account may not ask the Agent."
	case model.AgentSkipReportsFull:
		return skipped, "The thread holds the most reports it can. Delete one first."
	case model.AgentSkipBlocked:
		return skipped, "You blocked the subscription the thread runs on."
	case model.AgentSkipModelBlocked:
		return skipped, "You blocked the model the thread runs on."
	case model.AgentSkipAccountRemoved:
		return skipped, "The Claude account the thread runs on is removed. Choose another in the thread."
	case model.AgentSkipAccountNotAllowed:
		return skipped, "You may not use the Claude account the thread runs on. Choose another in the thread."
	case model.AgentSkipAccountPerTurn:
		return skipped, "The thread's agent runs on an account that costs money per turn. Choose an account in the thread."
	case model.AgentSkipModelGone:
		return skipped, "The model the thread runs on is no longer available. Choose another in the thread."
	case model.AgentSkipCodexNotChosen:
		return skipped, "The thread's agent starts on Codex, which only you can choose. Choose what it runs on in the thread."
	case model.AgentSkipCodexNotAllowed:
		return skipped, "You may not use Codex, which the thread runs on. Choose another in the thread."
	case model.AgentSkipCodexUnavailable:
		return skipped, "Codex cannot write replies on this server now. Open the thread to see why."
	case model.AgentSkipModelUnpriced:
		return skipped, "The price of the model the thread runs on is not known, so a spend limit cannot count it. Choose another in the thread."
	case model.AgentSkipAgent:
		return skipped, "The thread's agent is not available to you now. Open the thread to see why."
	case model.AgentSkipBudget:
		return skipped, "The spend limit for all projects is reached."
	case model.AgentSkipAutomationBudget:
		return skipped, "The daily spend limit for automations is reached."
	case errTurnLimit.Error():
		return failed, "The usage limit is reached."
	case errTurnDisabled.Error():
		if e.AgentKind == transcript.AgentCodex {
			return failed, "Codex is turned off on this server."
		}
		return failed, "Claude is turned off on this server."
	case errTurnCredentials.Error():
		if e.AgentKind == transcript.AgentCodex {
			return failed, "Codex is not signed in on the server, or its sign-in expired. Use Codex there once."
		}
		return failed, "The Claude account the thread runs on is not signed in, or its sign-in expired."
	case errTurnIsolation.Error():
		return failed, "The Agent is not available on this server."
	}
	return failed, "Open the thread to see why."
}
