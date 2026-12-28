package orchestrator

import (
	"cmp"
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/i18n"
	"deltaagent.app/delta-agent/internal/limits"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
)

// A task that a usage limit stopped.
//
// Task.UsageLimited is a hint: it is also set when the plan of a task that
// still works is used up, or from words on a screen. limitStop is the fact
// that Agent mode shows a person and tells a thread's agent, so it rests only
// on what Delta Agent or the agent CLI itself recorded:
//
//   - the queue holds the task for the plan's usage, or
//   - the last thing in the conversation of its latest run is the error of a
//     usage limit (model.ErrorUsageLimit). The transcript adapters write it
//     from the CLI's own error records. Delta Agent writes it when a CLI ended
//     at its start with that error (noteLimitAtStart), and for Antigravity CLI,
//     whose log says nothing at the limit (noteSilentLimit).
//
// Nothing is stored for it: a new message, a new run or a switch ends it.

const (
	// limitReadingLag is how much later than the stop a reading must be before
	// it can say that there is room again: providers count a little behind.
	limitReadingLag = 2 * time.Minute
	// silentLimitWindow is how long after a turn ended noteSilentLimit still
	// looks why.
	silentLimitWindow = 15 * time.Minute
	// silentLimitPatience is how long it waits for a reading of the plan that
	// is newer than the end of the turn.
	silentLimitPatience = 3 * time.Minute
)

var (
	msgLimitSilent = i18n.Define("server.status.limitSilent",
		"{plan} reached its usage limit ({window}), so the turn ended without a reply.",
		"Error line in a task's conversation. {plan} names the subscription and {window} its limit, for example \"Gemini · Weekly\".")
	msgLimitStart = i18n.Define("server.status.limitStart",
		"{plan} reached its usage limit, so the agent did not start.",
		"Error line in a task's conversation. {plan} names the subscription.")
)

// planTitle names a subscription for a person: "Claude Code (Work)", "ChatGPT".
func (o *Orchestrator) planTitle(ctx context.Context, kind, account string) string {
	if kind == transcript.AgentClaude {
		kindLabel, accountLabel := o.switchLabelParts(ctx, kind, account)
		return switchDisplayLabel(kindLabel, accountLabel, "")
	}
	return planName(kind, account)
}

// limitStop is the usage limit that keeps task from going on, nil when
// something else does or nothing. run is its latest run.
func (o *Orchestrator) limitStop(ctx context.Context, task model.Task, run *model.Run) *model.LimitStop {
	if task.Status == model.TaskQueued {
		h := task.QueueHold
		if h == nil || h.Reason != model.QueueHoldUsageExhausted {
			return nil
		}
		return &model.LimitStop{
			Kind: h.Kind, Account: h.Account, Label: o.planTitle(ctx, h.Kind, h.Account), Runner: h.Runner,
			Window: h.Window, ResetsAt: h.ResetsAt, Since: h.Since, Queued: true,
		}
	}
	if !task.UsageLimited || run == nil || run.AgentKind != task.AgentKind || !o.restsForLimit(task) {
		return nil
	}
	last := o.limitError(ctx, run.ID)
	if last == nil {
		return nil
	}
	if run.AgentModel != "" {
		// The version that ran, also when the task names a family.
		task.AgentModel = run.AgentModel
	}
	kind, account := planAccount(task)
	stop := &model.LimitStop{
		Kind: kind, Account: account, Label: o.planTitle(ctx, kind, account), Runner: task.RunnerID, Since: last.CreatedAt,
	}
	said := readLimitError(*last)
	stop.Window, stop.ResetsAt = said.window, said.resetsAt
	readStop(stop, o.cachedUsageSnapshot(task.RunnerID), task.AgentModel, time.Now())
	return stop
}

// latestLimitStop is limitStop for the latest run of task.
func (o *Orchestrator) latestLimitStop(ctx context.Context, task model.Task) (*model.LimitStop, error) {
	run, err := o.st.LatestRun(ctx, task.ID)
	if err != nil {
		return nil, err
	}
	return o.limitStop(ctx, task, run), nil
}

// readStop completes stop with the last reading of its plan: which limit it
// is, when it resets, and whether it has since. An old reading still counts
// for a limit that has not reset yet.
func readStop(stop *model.LimitStop, snap limits.Snapshot, mdl string, now time.Time) {
	for _, p := range snap.Providers {
		if p.Kind != stop.Kind || p.Account != stop.Account {
			continue
		}
		windows := windowsFor(p, mdl)
		if full := exhaustedWindow(windows, now); full != nil {
			stop.Window, stop.ResetsAt = cmp.Or(full.Label, full.Key), full.ResetsAt
			return
		}
		for _, w := range windows {
			// The limit that stopped it, whose reset has passed since.
			if (w.Limited || w.Percent >= 100) && w.ResetsAt != nil && w.ResetsAt.After(stop.Since) {
				at := w.ResetsAt.UTC()
				stop.Window, stop.ResetsAt = cmp.Or(w.Label, w.Key), &at
			}
		}
		if p.Status == limits.StatusOK && p.UpdatedAt != nil && len(windows) > 0 &&
			p.UpdatedAt.After(stop.Since.Add(limitReadingLag)) {
			stop.Reset = true
			return
		}
		break
	}
	stop.Reset = stop.ResetsAt != nil && !stop.ResetsAt.After(now)
}

// restsForLimit reports whether task is at rest in a way a usage limit can be
// the reason for. A permission request, a question and a pause at a spend
// limit wait for something else, whatever came before them.
func (o *Orchestrator) restsForLimit(task model.Task) bool {
	switch task.Status {
	case model.TaskReview, model.TaskFailed:
		return true
	case model.TaskNeedsInput:
		return o.taskWaitsFor(task.ID).kind == waitsPerson
	}
	return false
}

// limitError is the usage-limit error a run ended on: the last thing in its
// conversation apart from Delta Agent's status lines. Nil for any other end.
func (o *Orchestrator) limitError(ctx context.Context, runID string) *model.Message {
	last, err := o.st.LastSaid(ctx, runID)
	if err != nil {
		o.log.Debug("usage limit: read the end of a run", "run", runID, "err", err)
		return nil
	}
	if last == nil || last.Role != model.RoleSystem || last.Kind != model.KindError || last.ToolName != model.ErrorUsageLimit {
		return nil
	}
	return last
}

// limitSaid is what the text of a usage-limit error says itself.
type limitSaid struct {
	window   string
	resetsAt *time.Time
}

// claudeLimitRE reads Claude Code's words, which come before the next reading
// of the plan: "You've hit your 5-hour limit · resets 4:30pm (Europe/Amsterdam)",
// also with a day before the time ("resets Dec 28, 3pm").
var claudeLimitRE = regexp.MustCompile(`(?i)hit your (?:(5-hour|session|weekly|opus|sonnet) )?limit(?:.{0,8}resets (?:([a-z]{3}) ([0-9]{1,2})(?:,| at)* )?([0-9]{1,2})(?::([0-9]{2}))? ?([ap])m \(([A-Za-z0-9_+/-]+)\))?`)

func readLimitError(m model.Message) limitSaid {
	g := claudeLimitRE.FindStringSubmatch(m.Content)
	if g == nil {
		return limitSaid{}
	}
	said := limitSaid{window: map[string]string{
		"5-hour": "5-hour", "session": "5-hour", "weekly": "Weekly", "opus": "Weekly · Opus", "sonnet": "Weekly · Sonnet",
	}[strings.ToLower(g[1])]}
	zone, err := time.LoadLocation(g[7])
	if g[4] == "" || err != nil {
		return said
	}
	hour, _ := strconv.Atoi(g[4])
	minute, _ := strconv.Atoi(g[5])
	if hour > 12 || minute > 59 {
		return said
	}
	hour %= 12
	if strings.EqualFold(g[6], "p") {
		hour += 12
	}
	from := m.CreatedAt.In(zone)
	at := time.Date(from.Year(), from.Month(), from.Day(), hour, minute, 0, 0, zone)
	if g[2] != "" {
		month, err := time.Parse("Jan", g[2])
		if err != nil {
			return said
		}
		day, _ := strconv.Atoi(g[3])
		at = time.Date(from.Year(), month.Month(), day, hour, minute, 0, 0, zone)
		if at.Before(from) {
			at = at.AddDate(1, 0, 0)
		}
	} else if !at.After(from) {
		at = at.AddDate(0, 0, 1)
	}
	at = at.UTC()
	said.resetsAt = &at
	return said
}

// limitStored marks a task after the error of its usage limit was stored, and
// tells the panel and the thread that started it: before that they would read
// a conversation without it.
func (o *Orchestrator) limitStored(ctx context.Context, taskID, runID, text string) {
	if !o.markUsageLimitedRun(ctx, taskID, runID, "transcript", usageLimitSnippet(text)) {
		o.publish(events.TaskUpdated, taskID, runID, 0)
	}
}

// appendLimitError writes the error of a usage limit that no log of the agent
// has.
func (o *Orchestrator) appendLimitError(ctx context.Context, taskID, runID, sourceKey string, line statusLine) error {
	seq, inserted, err := o.st.InsertMessage(ctx, model.Message{
		RunID: runID, Role: model.RoleSystem, Kind: model.KindError, ToolName: model.ErrorUsageLimit,
		Content: line.text, ContentMsg: line.msg, SourceKey: sourceKey, CreatedAt: time.Now().UTC(),
	})
	if err != nil || !inserted {
		return err
	}
	o.publish(events.MessageAppended, taskID, runID, seq)
	o.limitStored(ctx, taskID, runID, line.text)
	return nil
}

// planLimitRE are the words the CLIs use for a used-up plan. A rate limit that
// passes by itself is not one, so this is narrower than isUsageLimitText.
var planLimitRE = regexp.MustCompile(`(?i)you.?ve hit your (?:[a-z0-9-]+ ){0,3}limit|usage limit (?:reached|exceeded)|reached (?:your|its|the) usage limit|out of plan usage|quota (?:limit )?reached`)

// noteLimitAtStart records that a CLI ended while it started because of a
// usage limit, given its screen. A resumed session draws the conversation
// again, with words of the model, so its screen proves nothing.
func (o *Orchestrator) noteLimitAtStart(ctx context.Context, task model.Task, run model.Run, screen string) {
	if run.Resumed || !planLimitRE.MatchString(strings.Join(strings.Fields(screen), " ")) {
		return
	}
	kind, account := planAccount(task)
	line := sayStatus(msgLimitStart, i18n.Args{"plan": o.planTitle(ctx, kind, account)})
	if err := o.appendLimitError(ctx, task.ID, run.ID, "delta-agent:limit-start", line); err != nil {
		o.log.Warn("usage limit: record it at the start", "task", task.ID, "err", err)
	}
}

// agyQuotaRE is the heading of the menu Antigravity CLI opens at a limit.
var agyQuotaRE = regexp.MustCompile(`(?i)^\W*quota (?:limit )?(?:reached|exceeded|exhausted)`)

// noteSilentLimit looks why a task of Antigravity CLI came to rest without a
// reply. At a usage limit its log just ends, so the plan's own reading decides:
// used up for the model of the task means that the limit ended the turn. What
// stands on the screen only rules things out. It returns true while a
// reading that is new enough is still to come; the news waits for it.
func (o *Orchestrator) noteSilentLimit(ctx context.Context, t store.RestingTask, now time.Time) (wait bool) {
	if t.Status != model.TaskReview && t.Status != model.TaskNeedsInput || t.RunID == "" {
		return false
	}
	task, err := o.st.GetTask(ctx, t.TaskID)
	if err != nil || task == nil || task.AgentKind != transcript.AgentAgy || task.Status != t.Status {
		return false
	}
	ended := task.UpdatedAt
	turn := t.RunID + ":" + strconv.FormatInt(t.StatusEvent, 10)
	if now.Sub(ended) > silentLimitWindow || o.followUps.explained[t.TaskID] == turn {
		return false
	}
	if t.Status == model.TaskNeedsInput && !o.showsQuotaMenu(t.TaskID) {
		return false
	}
	if last, err := o.st.LastSaid(ctx, t.RunID); err != nil || last == nil || last.ToolName == model.ErrorUsageLimit {
		return false
	}
	if answered, err := o.st.QuestionAnswered(ctx, t.RunID); err != nil || answered {
		return false
	}
	if now.Sub(ended) < o.timing.followUpQuiet {
		return true // its last words may still be on their way
	}
	explained := func() {
		if o.followUps.explained == nil {
			o.followUps.explained = map[string]string{}
		}
		o.followUps.explained[t.TaskID] = turn
	}
	run, err := o.st.GetRun(ctx, t.RunID)
	if err != nil || run == nil {
		return false
	}
	if run.AgentModel != "" {
		task.AgentModel = run.AgentModel
	}
	snap, ok := o.usageSnapshotFor(ctx, task.RunnerID)
	if hold := assessUsage(*task, snap, ok, time.Now()).hold; hold != nil {
		explained()
		line := sayStatus(msgLimitSilent, i18n.Args{"plan": o.planTitle(ctx, hold.Kind, hold.Account), "window": hold.Window})
		if err := o.appendLimitError(ctx, task.ID, t.RunID, "delta-agent:limit:"+strconv.FormatInt(t.StatusEvent, 10), line); err != nil {
			o.log.Warn("usage limit: record the end of a turn", "task", task.ID, "err", err)
		}
		return false
	}
	kind, account := planAccount(*task)
	p, trusted := trustedProvider(snap, kind, account, time.Now())
	if ok && trusted && p.UpdatedAt.Before(ended) && now.Sub(ended) < silentLimitPatience {
		return true
	}
	explained()
	return false
}

// showsQuotaMenu reports whether a task in needs_input stands at Antigravity's
// menu for a reached limit. Its heading is the CLI's: a question of the model
// and a permission request are read as such and never get here.
func (o *Orchestrator) showsQuotaMenu(taskID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar := o.active[taskID]
	if ar == nil || ar.dialog == nil || ar.dialog.Request != nil || prompt.Question(ar.run.AgentKind, ar.dialog) != nil {
		return false
	}
	return agyQuotaRE.MatchString(ar.dialog.Title) || agyQuotaRE.MatchString(ar.dialog.Question)
}

// limitWords is a LimitStop for an agent, in facts of Delta Agent only.
func limitWords(stop *model.LimitStop) string {
	out := stop.Label
	if stop.Window != "" {
		out += ", " + stop.Window + " limit"
	}
	switch {
	case stop.Reset:
		out += ", has room again"
	case stop.ResetsAt != nil:
		out += ", resets at " + stop.ResetsAt.UTC().Format(time.RFC3339)
	default:
		out += ", reset time not known"
	}
	return out
}
