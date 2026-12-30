package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/transcript"
	"deltaagent.app/delta-agent/internal/webread"
)

const (
	maxThreadInput    = 32 << 10
	maxThreadReply    = 64 << 10
	threadTurnTimeout = 3 * time.Minute

	// maxPersonTurns is how many messages people send may run beyond the
	// slots shared with tasks, for the whole server: one for a long reply and
	// one to say "stop everything" beside it. Each may use the memory of a
	// task ([task_scope] memory_max), so it stays small.
	maxPersonTurns = 2
)

// Only private thread messages cross the provider boundary. No task, project,
// session handle or credential belongs here.
type turnText struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type turnProvider func(context.Context, []turnText, func(string)) (string, *model.Usage, error)

// Keep complete pairs, newest first for budgeting. A failed or cancelled
// attempt is never replayed, even when it follows the last successful pair,
// except a stopped reply the person continued from.
func turnInput(history []model.AgentMessage, question string) []turnText {
	var messages []turnText
	for i := keptFrom(history); i < len(history); i++ {
		if answered(history, i) {
			messages = append(messages, turnText{"user", history[i-1].Content}, turnText{"assistant", history[i].Content})
		}
	}
	return append(messages, turnText{"user", question})
}

// keptFrom is where the history a turn sends starts: the newest complete
// pairs within 128 KiB.
func keptFrom(history []model.AgentMessage) int {
	remaining := 128 << 10
	start := len(history)
	for i := len(history) - 1; i > 0; i-- {
		if !answered(history, i) {
			continue
		}
		remaining -= len(history[i].Content) + len(history[i-1].Content)
		if remaining < 0 {
			break
		}
		start = i - 1
	}
	return start
}

// answered reports whether history[i] is the reply of a completed pair, or
// a stopped reply the person continued from.
func answered(history []model.AgentMessage, i int) bool {
	return i > 0 && history[i].Role == "assistant" && (history[i-1].State == model.TurnCompleted || history[i-1].Continued)
}

// continueFrom marks the stopped turn seq as continued in history, as the
// store does when the new turn starts. It needs a kept partial reply.
func continueFrom(history []model.AgentMessage, seq int64) error {
	for i, m := range history {
		if m.Stopped && m.Turn == seq {
			history[i-1].Continued = true
			return nil
		}
	}
	return conflict("turn %d has no stopped reply to continue from", seq)
}

type threadTurns struct {
	mu   sync.Mutex // serializes admission, stop and settlement, never held over inference
	live map[string]*liveTurn
	// reports are the report jobs running, by report id (thread_reports.go).
	reports map[string]*liveReport
	// setups are the proposals of agents being written, by setupKey
	// (thread_agent_setup.go).
	setups map[string]*liveSetup
	run    turnProvider
	// search and page are web research's two steps (thread_research.go).
	search turnSearcher
	page   pageReader
	// tools holds the running turns' credentials: a hash to *TurnTools
	// (thread_actions.go).
	tools sync.Map
	wg    sync.WaitGroup
}

type liveTurn struct {
	owner   string
	seq     int64
	cancel  context.CancelFunc
	stopped bool
	draft   string
	done    chan struct{}
	// scheduled is set for a turn a schedule started (thread_schedules.go).
	scheduled *scheduledTurn
	// followUp is set for an automatic turn (thread_follow_ups.go).
	followUp bool
	// asked is the conversation without its files and Work sources when the
	// turn researches the web, else nil. research is replaced, never
	// changed in place.
	asked    []turnText
	research *model.TurnResearch
	// turnTaint is what it was sent. Research of its own adds to that once it
	// ran, and so does a task it reads.
	turnTaint
	// run is the account, model and effort it runs on.
	run *chatRun
	// zone is the time zone of the person who asked, "" when it is not known.
	zone string
	// kept is set when it holds one of the maxPersonTurns places instead of
	// a shared slot.
	kept bool
}

var (
	errTurnCredentials = errors.New("credentials_unavailable")
	errTurnDisabled    = errors.New("provider_disabled")
	errTurnIsolation   = errors.New("isolation_unavailable")
	errTurnLimit       = errors.New("usage_exhausted")
)

func (o *Orchestrator) initThreadTurns() {
	o.turns.live = make(map[string]*liveTurn)
	o.turns.reports = make(map[string]*liveReport)
	o.turns.setups = make(map[string]*liveSetup)
	o.turns.run = o.runTurn
	o.turns.search = o.runSearch
	o.turns.page = (&webread.Reader{Offline: o.Offline}).Read
	if o.st == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pending, err := o.st.PendingThreadTurns(ctx)
	if err != nil {
		o.log.Error("read interrupted Agent turns", "err", err)
		return
	}
	for _, p := range pending {
		_, changed, err := o.st.SettleThreadTurn(ctx, p.Owner, p.ID, p.Turn, model.TurnFailed, "", "interrupted", store.TurnRecord{Again: true})
		if err = o.threadChanged(p.Owner, p.ID, changed, err); err != nil {
			o.log.Error("interrupt Agent turn", "err", err)
		}
	}
	o.recoverAgentActions(ctx)
	o.recoverThreadPlans(ctx)
	o.interruptReportJobs(ctx)
	o.interruptThreadAgentSetups(ctx)
}

// reserveTurn admits one turn, report, proposal of agents or scheduled run that is to run on
// pick (chatRunFor), and takes a slot for it.
func (o *Orchestrator) reserveTurn(ctx context.Context, pick chatPick) error {
	return o.reserveTurnFor(ctx, pick, "")
}

// reserveTurnFor is reserveTurn for work on one project, which its pause
// holds too.
func (o *Orchestrator) reserveTurnFor(ctx context.Context, pick chatPick, project string) error {
	_, err := o.reserveSlot(ctx, pick, project, false)
	return err
}

// reserveSlot takes a shared slot. When every one is in use and person says
// that a person sent the message, it takes one of the maxPersonTurns places
// instead and returns kept: releaseMessage gives back the same one.
func (o *Orchestrator) reserveSlot(ctx context.Context, pick chatPick, project string, person bool) (kept bool, err error) {
	if pick.err != nil {
		return false, pick.err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.closed || o.startsStopped {
		return false, ErrUnavailable
	}
	if pause := o.pausedFor(project); pause != nil {
		return false, &PausedError{Pause: *pause}
	}
	used, _, err := o.slotsInUseLocked(ctx, "")
	if err != nil {
		return false, err
	}
	if limit := o.conf().Queue.MaxConcurrent; limit > 0 && used >= limit {
		if !person || o.personTurns >= maxPersonTurns {
			return false, &QueueFullError{Message: "all local slots in use"}
		}
		o.personTurns++
		return true, nil
	}
	o.turnSlots++
	return false, nil
}

// releaseMessage gives back what reserveSlot took. A kept place is no queue
// slot, so nothing in the queue waits for it.
func (o *Orchestrator) releaseMessage(kept bool) {
	if !kept {
		o.releaseTurn()
		return
	}
	o.mu.Lock()
	o.personTurns--
	o.mu.Unlock()
}

func (o *Orchestrator) releaseTurn() {
	o.mu.Lock()
	o.turnSlots--
	o.mu.Unlock()
	o.kickQueue()
}

// StartThreadTurn sends one message. continueTurn, unless 0, is a stopped
// turn to go on from: its partial reply joins the history sent from now on.
func (o *Orchestrator) StartThreadTurn(ctx context.Context, owner, id, clientID, content string, continueTurn int64) (model.AgentMessage, error) {
	var zero model.AgentMessage
	if strings.TrimSpace(clientID) == "" || len(clientID) > 128 || strings.TrimSpace(content) == "" || len(content) > maxThreadInput {
		return zero, fmt.Errorf("%w: client_id (1 to 128 bytes) and content (1 to 32768 bytes) required", ErrInvalid)
	}
	if continueTurn < 0 {
		return zero, fmt.Errorf("%w: continue_turn is a turn's sequence number", ErrInvalid)
	}
	pick := o.chatRunFor(ctx, owner, id)              // thread_choice.go
	sources := o.prepareThreadSources(ctx, owner, id) // thread_sources.go
	t := &o.turns
	t.mu.Lock()
	defer t.mu.Unlock()
	v, err := o.st.GetThread(ctx, owner, id)
	if err != nil {
		return zero, err
	}
	// A transport retry is a read, even during a pause or at capacity.
	for _, m := range v.Messages {
		if m.ClientID == clientID {
			if m.Content != content {
				return zero, conflict("%s", store.ErrThreadConflict)
			}
			return m, nil
		}
	}
	if v.Archived || t.live[id] != nil {
		return zero, conflict("%s", store.ErrThreadConflict)
	}
	if continueTurn != 0 {
		if err = continueFrom(v.Messages, continueTurn); err != nil {
			return zero, err
		}
	}
	files, err := o.threadTurnFiles(ctx, owner, id)
	if err != nil {
		return zero, err
	}
	agent, err := o.threadAgentPart(ctx, owner, id)
	if err != nil {
		return zero, err
	}
	actions, rests, err := o.earlierTurns(ctx, owner, id, v.Messages, turnTaint{untrusted: files != "", workText: sources != nil})
	if err != nil {
		return zero, err
	}
	// Only a person's own signed-in session is surely a person: a token may be
	// a script's, which waits for a shared slot like everything automatic.
	kept, err := o.reserveSlot(ctx, pick, "", sourceReaderFrom(ctx).SignedIn)
	if err != nil {
		return zero, err
	}
	m, changed, err := o.st.StartThreadTurn(ctx, owner, id, clientID, content, continueTurn)
	if err != nil || !changed {
		o.releaseMessage(kept)
		return m, o.threadChanged(owner, id, false, err)
	}
	input := turnInput(v.Messages, m.Content)
	a := &liveTurn{owner: owner, seq: m.Seq, turnTaint: rests, run: pick.run, kept: kept}
	if v.Research {
		a.asked = input
	}
	o.launchTurn(ctx, id, a, withTurnPart(input, turnActionsRole, actions), agent, sources, files)
	return m, nil
}

// launchTurn registers and runs a turn the store holds pending. The caller
// holds o.turns.mu, has reserved its slot and set a.asked for a turn that
// researches the web. The agent goes first; Work sources, then files, just
// before the input's last message.
func (o *Orchestrator) launchTurn(ctx context.Context, id string, a *liveTurn, input []turnText, agent string, sources *preparedSources, files string) {
	runCtx, cancel := context.WithTimeout(context.WithValue(o.schedCtx, chatRunKey{}, a.run), a.run.timeout())
	a.zone = sourceReaderFrom(ctx).Zone
	a.cancel, a.done = cancel, make(chan struct{})
	if a.asked != nil {
		a.research = &model.TurnResearch{Phase: model.ResearchSearching}
	}
	o.turns.live[id] = a
	input = withThreadAgent(withTurnFiles(o.attachThreadSources(ctx, id, a.seq, input, sources), files), agent)
	o.threadChanged(a.owner, id, true, nil)
	o.turns.wg.Go(func() { o.executeTurn(runCtx, id, a, input) })
}

func (o *Orchestrator) executeTurn(ctx context.Context, id string, a *liveTurn, history []turnText) {
	defer a.cancel()
	// A private invalidation prompts the owner to fetch a coherent snapshot.
	// A draft is disposable. Only a stopped turn saves its last one, and
	// later prompts leave it out until the person continues from it.
	emit := func(draft string) {
		o.turns.mu.Lock()
		defer o.turns.mu.Unlock()
		if ctx.Err() == nil {
			a.draft = draft
			o.threadChanged(a.owner, id, true, nil)
		}
	}
	var reply string
	var usage, searchUsage *model.Usage
	var err error
	started, automated := time.Now(), a.followUp || a.scheduled != nil && a.scheduled.due
	if a.scheduled == nil && !a.followUp { // those were checked before they started
		err = o.checkChatBudget(ctx, a.run, false)
	}
	if err == nil && a.asked != nil {
		history, searchUsage, err = o.researchTurn(ctx, id, a, history)
	}
	if err == nil {
		reply, usage, err = o.answerTurn(ctx, id, a, history, emit)
	}
	usage = addUsage(searchUsage, usage)
	o.recordChatSpend(a.run, started, usage, automated)
	o.turns.mu.Lock()
	defer o.turns.mu.Unlock()
	defer close(a.done)
	defer delete(o.turns.live, id)
	defer o.releaseMessage(a.kept)
	state, failure := model.TurnFailed, "provider_failed"
	switch {
	case a.stopped:
		state, failure = model.TurnCancelled, ""
	case ctx.Err() != nil || errors.Is(err, context.Canceled):
		failure = "interrupted"
	case errors.Is(err, errTurnCredentials):
		failure = errTurnCredentials.Error()
	case errors.Is(err, errTurnDisabled):
		failure = errTurnDisabled.Error()
	case errors.Is(err, errTurnIsolation):
		failure = errTurnIsolation.Error()
	case errors.Is(err, errTurnLimit):
		failure = "usage_exhausted"
	case budgetReached(err) != "":
		failure = budgetReached(err)
	case err == nil && strings.TrimSpace(reply) != "" && len(reply) <= maxThreadReply:
		state, failure = model.TurnCompleted, ""
	case err == nil && len(reply) > maxThreadReply && a.scheduled != nil && a.scheduled.report:
		failure = "too_long"
	}
	switch state {
	case model.TurnCancelled:
		reply = a.draft
	case model.TurnFailed:
		reply = ""
	}
	save, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rec := store.TurnRecord{Usage: usage, Research: settledResearch(a.research), Run: a.run.record()}
	// Cut off by Delta Agent itself, an automatic turn is done over.
	rec.Again = a.followUp && state == model.TurnFailed && (o.schedCtx.Err() != nil || errors.Is(err, errTurnLimit) || budgetReached(err) != "")
	defer o.kickFollowUps() // what came in meanwhile, or waited for a message
	if a.scheduled != nil {
		// Whatever the outcome, the schedule loop announces it.
		defer o.kickSchedule()
		if a.scheduled.report && state == model.TurnCompleted {
			if failure = o.saveScheduledReport(save, id, a, reply, rec); failure == "" {
				return
			}
			state, reply = model.TurnFailed, ""
		}
	}
	_, changed, err := o.st.SettleThreadTurn(save, a.owner, id, a.seq, state, reply, failure, rec)
	if err = o.threadChanged(a.owner, id, changed, err); err != nil && !errors.Is(err, store.ErrNotFound) {
		o.log.Error("settle Agent turn", "err", err)
	}
}

// answerTurn writes the reply. A turn that answers in the thread gets its
// tools for as long as that takes; a report is only text, so it gets none.
// Whether the reply rests on untrusted text is recorded first: every later
// turn that is sent it has to know.
func (o *Orchestrator) answerTurn(ctx context.Context, id string, a *liveTurn, history []turnText, emit func(string)) (string, *model.Usage, error) {
	r := a.research
	rests := a.turnTaint
	rests.untrusted = rests.untrusted || r != nil && (len(r.Queries) > 0 || len(r.Pages) > 0 ||
		r.Problem != "" && r.Problem != model.ResearchSearchUnavailable) // then nothing was looked for
	var err error
	if rests.untrusted {
		err = o.st.MarkTurnUntrusted(ctx, a.owner, id, a.seq)
	}
	if rests.taskOutput && err == nil {
		err = o.st.MarkTurnTaskOutput(ctx, a.owner, id, a.seq)
	}
	if rests.workText && err == nil {
		err = o.st.MarkTurnWorkText(ctx, a.owner, id, a.seq)
	}
	if err != nil {
		if ctx.Err() == nil {
			o.log.Error("record what an Agent turn rests on", "err", err)
		}
		return "", nil, err
	}
	if a.scheduled == nil || !a.scheduled.report {
		tools, err := o.openTurnTools(ctx, a.owner, id, a.seq, rests)
		if err != nil {
			return "", nil, err
		}
		tools.zone = a.zone
		defer tools.end()
		ctx = context.WithValue(ctx, turnToolsKey{}, tools)
	}
	history, err = o.turnWithNotes(ctx, id, a, history)
	if err != nil {
		return "", nil, err
	}
	return o.turns.run(ctx, history, emit)
}

func (o *Orchestrator) StopThreadTurn(ctx context.Context, owner, id string, seq int64) (model.AgentMessage, error) {
	t := &o.turns
	t.mu.Lock()
	a := t.live[id]
	if a != nil && a.owner == owner && a.seq == seq {
		a.stopped = true
		a.cancel()
		t.mu.Unlock()
		select {
		case <-ctx.Done():
			return model.AgentMessage{}, ctx.Err()
		case <-a.done:
		}
	} else {
		t.mu.Unlock()
	}
	// Also handles duplicate stops and orphaned openers after a store error.
	m, changed, err := o.st.FinishThreadTurn(ctx, owner, id, seq, model.TurnCancelled, "")
	return m, o.threadChanged(owner, id, changed, err)
}

func (o *Orchestrator) cancelThreadTurns(owner, id string) {
	o.turns.mu.Lock()
	defer o.turns.mu.Unlock()
	for key, a := range o.turns.live {
		if (owner == "" || a.owner == owner) && (id == "" || key == id) {
			a.stopped = true
			a.cancel()
		}
	}
	for _, j := range o.turns.reports {
		if (owner == "" || j.owner == owner) && (id == "" || j.thread == id) {
			j.stopped = true
			j.cancel()
		}
	}
	for _, j := range o.turns.setups {
		if (owner == "" || j.owner == owner) && id == "" {
			j.stopped = true
			j.cancel()
		}
	}
}

func (o *Orchestrator) closeThreadTurns() {
	// Close has refused new reservations and cancelled schedCtx, and bounds
	// this wait. Pass the admission lock before Wait so a reserved turn has
	// registered its worker.
	o.turns.mu.Lock()
	o.turns.mu.Unlock()
	o.turns.wg.Wait()
}

// runTurn has the agent CLI of ctx's run write the reply.
func (o *Orchestrator) runTurn(ctx context.Context, history []turnText, emit func(string)) (string, *model.Usage, error) {
	if chatRunFrom(ctx).kind() == transcript.AgentCodex {
		return o.runCodexTurn(ctx, history, emit)
	}
	return o.runClaudeTurn(ctx, history, emit)
}

// checkTurnLimit refuses a step while the plan of the run's account is full,
// and records when it has room again.
func (o *Orchestrator) checkTurnLimit(ctx context.Context, run *chatRun) error {
	snap, ok := o.usageSnapshotFor(ctx, "")
	if hold := assessUsage(run.task(), snap, ok, time.Now()).hold; hold != nil {
		run.ran.ResetsAt = hold.ResetsAt
		return errTurnLimit
	}
	return nil
}
