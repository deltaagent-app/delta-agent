package orchestrator

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"

	"deltaagent.app/delta-agent/internal/agentsetup"
	"deltaagent.app/delta-agent/internal/artifacts"
	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/container"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/herdr"
	"deltaagent.app/delta-agent/internal/i18n"
	issuespkg "deltaagent.app/delta-agent/internal/issues"
	"deltaagent.app/delta-agent/internal/learnings"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modules"
	"deltaagent.app/delta-agent/internal/prompt"
	"deltaagent.app/delta-agent/internal/subtasks"
	"deltaagent.app/delta-agent/internal/transcript"
	"deltaagent.app/delta-agent/internal/worktree"
)

// timings are the prompt-recovery and transcript-tailer waits. New sets
// defaultTimings; a test may shorten them on an Orchestrator before it
// starts a task (shortTimings), and nothing changes them after that.
type timings struct {
	// resubmitGrace is how long a resubmitted Enter has to start the turn.
	resubmitGrace time.Duration
	// promptRecoveryPoll is the status and screen cadence while a stalled
	// prompt waits for a chance to be sent.
	promptRecoveryPoll time.Duration
	// screenSettleQuiet is how long the screen must stay unchanged before a
	// parked initial prompt is typed; screenSettleMax caps the whole wait.
	screenSettleQuiet time.Duration
	screenSettleMax   time.Duration
	screenSettlePoll  time.Duration
	// promptLeftHold is how long a Codex prompt the runtime answered as
	// delivered must stay in the input box to count as never sent.
	promptLeftHold time.Duration
	// briefLostHold is how long Codex must sit idle, after an answered
	// startup dialog, with its input box drawn and neither holding nor
	// echoing the brief before the brief counts as lost and is typed again
	// (afterDialog). Codex took the brief within half a second of the
	// answer in the runs this was measured on.
	briefLostHold time.Duration
	// tailTick is how often the transcript tailer reads the native log.
	tailTick time.Duration
	// notifyDialogWait is how long a needs_input notification waits for the
	// blocked agent's dialog to be read, so it can carry the question.
	notifyDialogWait time.Duration
	// reviewNoticeWait is how long a settle into review must last before it
	// is announced (reviewIsNews).
	reviewNoticeWait time.Duration
	// spendInterruptEvery is how long an agent paused at its task limit that
	// is still spending gets before it is interrupted again.
	spendInterruptEvery time.Duration
	// bakeOffReadyGrace is how long every contender of a bake-off must have
	// been settled before it is announced as ready to compare. It covers a
	// turn whose background work is only read a moment after it settled, and
	// a follow-up that starts the next turn at once.
	bakeOffReadyGrace time.Duration
	// News of tasks for an Agent thread goes out once nothing came in for
	// followUpQuiet, at the latest followUpWait after the first of it, and
	// after at most followUpChecks when checks of a task still run. What was
	// refused is tried again after followUpRetry, and every task is looked at
	// each followUpScan.
	followUpQuiet, followUpWait, followUpChecks time.Duration
	followUpRetry, followUpScan                 time.Duration
	// planQuiet is how long the work of plans waits after a change, so that
	// changes which come together are looked at once.
	planQuiet time.Duration
	// dialogPoll is the read cadence while waiting for a dialog to be redrawn.
	dialogPoll time.Duration
	// answerPoll is the status cadence while confirming an answer.
	answerPoll time.Duration
	// answerConfirm bounds how long AnswerDialog waits for the dialog to close
	// or be replaced by the next one.
	answerConfirm time.Duration
	// noteSettle is how long a typed note rests before Enter. Codex takes
	// characters that arrive at once for a paste, and an Enter right behind them
	// for a line break in it.
	noteSettle time.Duration
	// turnStartPoll is the status cadence after an Enter.
	turnStartPoll time.Duration
	// transcriptPoll is the agent.get cadence while waiting for the session id
	// or the native log, and transcriptSlowPoll the cadence once the log is
	// overdue.
	transcriptPoll, transcriptSlowPoll time.Duration
	// turnEndWait bounds the wait for a settled turn's end in the agent's log,
	// read every turnEndPoll.
	turnEndWait, turnEndPoll time.Duration
}

// newTimings gives a new orchestrator its waits. A variable so the test binary
// can shorten them.
var newTimings = defaultTimings

func defaultTimings() timings {
	return timings{
		resubmitGrace:       5 * time.Second,
		promptRecoveryPoll:  300 * time.Millisecond,
		screenSettleQuiet:   time.Second,
		screenSettleMax:     6 * time.Second,
		screenSettlePoll:    150 * time.Millisecond,
		promptLeftHold:      2 * time.Second,
		briefLostHold:       3 * time.Second,
		tailTick:            time.Second,
		notifyDialogWait:    2 * time.Second,
		reviewNoticeWait:    3 * time.Second,
		spendInterruptEvery: 20 * time.Second,
		bakeOffReadyGrace:   5 * time.Second,
		followUpQuiet:       10 * time.Second,
		followUpWait:        time.Minute,
		followUpChecks:      10 * time.Minute,
		followUpRetry:       30 * time.Second,
		followUpScan:        5 * time.Minute,
		planQuiet:           3 * time.Second,
		dialogPoll:          120 * time.Millisecond,
		answerPoll:          250 * time.Millisecond,
		answerConfirm:       3 * time.Second,
		noteSettle:          250 * time.Millisecond,
		turnStartPoll:       200 * time.Millisecond,
		transcriptPoll:      500 * time.Millisecond,
		transcriptSlowPoll:  5 * time.Second,
		turnEndWait:         2 * time.Second,
		turnEndPoll:         250 * time.Millisecond,
	}
}

const (
	// agentStartTimeout bounds the agent.start RPC itself.
	agentStartTimeout = 60 * time.Second
	// agentReadyTimeout is the hard budget for a freshly launched agent to be
	// classified as idle, done or blocked. Past it an unknown agent is failed
	// instead of being parked in needs_input forever.
	agentReadyTimeout = 90 * time.Second
	turnTimeout       = 30 * time.Minute
	// activityGrace is how long a delivery waits to see the turn start. It
	// covers herdr's ~5 s agent_prompt_stalled verdict plus one resubmit.
	activityGrace = 12 * time.Second
	// activityTouchInterval throttles run.last_activity_at writes from the
	// transcript tailer so a busy turn moves the dashboard clock without a
	// database write per message.
	activityTouchInterval = 2 * time.Second
	// usagePersistInterval throttles usage writes during a busy turn. The first
	// non-zero report is always written immediately.
	usagePersistInterval = 2 * time.Second
	// exitUsagePoll is how often a run that just ended is read for the
	// agent's closing usage record.
	exitUsagePoll = 250 * time.Millisecond
	// worktreeCreateTimeout bounds the git inspection/checkout work that must
	// finish even when the HTTP request or scheduler context is cancelled.
	// Killing git midway can leave a directory that blocks every later retry.
	worktreeCreateTimeout = 2 * time.Minute
	// worktreePersistTimeout keeps the create-to-SQLite window independent of
	// caller cancellation, so cancellation cannot leave a completed checkout
	// unrecorded.
	worktreePersistTimeout = 10 * time.Second
	// ShutdownGrace leaves time for a cancelled worktree create, its bounded
	// cleanup/persistence, and the cancelled start's final state write.
	ShutdownGrace = worktreeCreateTimeout + 3*worktreePersistTimeout
	// shutdownDrainFloor is the least Close waits for its drain when
	// BeginShutdown ran so long ago that little of ShutdownGrace is left. The
	// exit usage reads and request lookups that Close has just cancelled
	// return within it, and must not write after the store closes.
	shutdownDrainFloor = 5 * time.Second
	// snapshotTimeout bounds the checkout snapshot taken before a run without
	// a worktree starts. A seeded index makes it a stat pass over tracked
	// files plus hashing of changed and untracked ones; past the budget the
	// task starts without a diff.
	snapshotTimeout = 60 * time.Second
)

// promptRecoveryWindow is how long a stalled prompt is watched for a chance to
// send it. It matches agentReadyTimeout: a Claude agent that herdr already
// reports idle can take as long again to draw its UI while its SessionStart
// hooks run (20 to 40 s was seen with several tasks starting together). A var
// so tests can shorten it.
var promptRecoveryWindow = agentReadyTimeout

// nativeTranscriptWait is how long the tailer looks for the native session log
// at full speed before telling the human it is missing, counted from when the
// agent took its brief: Claude Code writes the log only once it reads the
// first prompt, which a first-run dialog and slow session hooks can hold back
// well past launch. It keeps looking afterwards, at
// transcriptSlowPoll. A var so tests can shorten it.
var nativeTranscriptWait = 25 * time.Second

// exitUsageWait bounds how long a run that just ended is watched for the
// agent's closing usage record. Claude Code writes it while it shuts down,
// once the platform has closed its workspace; a killed agent never writes it.
// A var so tests can shorten it.
var exitUsageWait = 15 * time.Second

// startReadyTimeout bounds how long a start waits for the herdr reconnect
// supervisor to reach a live session before staging a run. It is a var so tests
// can shorten the wait; production uses 15s.
var startReadyTimeout = 15 * time.Second

// afterWorktreePersist is a test seam for the narrow cancellation window after
// the run records its checkout and before startTask creates a workspace.
var afterWorktreePersist = func() {}

// startIntent is the terminal action the user asked for while a start attempt
// was in flight. It is written under Orchestrator.mu.
type startIntent uint8

const (
	startIntentNone startIntent = iota
	startIntentStop
	startIntentDone
)

// startAttempt is one in-flight StartTask. cancel aborts the herdr calls that
// stage the run; intent records a Stop/MarkDone that arrived mid-start so the
// attempt can clean up instead of overwriting the user's terminal state with
// failed. repo backs the queue's per-machine and per-repository slot
// accounting while the run row does not exist yet: it is the attempt's slot
// key (slotKey), the repository itself for a task on this server.
type startAttempt struct {
	cancel context.CancelFunc
	intent startIntent
	repo   string
	// counted reports that the attempt's run row exists and is not ended, so
	// the store's slot count covers it and the in-flight count must not. It
	// changes only under o.mu, in the same critical section as the row write:
	// startCreateRun sets it, and startUpdateRun keeps it in step with the
	// row's status (clearing it when it ends the row).
	counted bool
	// switching reports that this attempt is the start of a task switch. Its
	// first created run id is recorded in o.switching so the switch guard
	// allows markers from the new run while skipping the old one.
	switching bool
}

var errStartCancelled = errors.New("start cancelled by user")

// resumedDeliveryMarker is run.prompt_delivery_id for a resumed attempt. It
// records that the task prompt was deliberately not delivered: the agent
// already has the thread and the human sends the next turn.
const resumedDeliveryMarker = "resumed"

// startOptions are the per-call start decisions. RequireQueued is used by
// autostart: it refuses to revive anything that is no longer queued, which
// closes the race where a Stop lands after the autostart goroutine was
// scheduled. Resume is used by RetryTask only; a manual start always begins a
// fresh agent session. Force starts a queued task whose account is out of
// plan usage. A switch that keeps the session resumes too.
type startOptions struct {
	RequireQueued bool
	Resume        bool
	Force         bool
	// Handoff overrides the conversation a fresh session is handed (a
	// switch; a move uses moveHandoff instead).
	Handoff string
	// SwitchFrom and SwitchTo name the subscriptions in a switch's starting
	// status line.
	SwitchFrom string
	SwitchTo   string
	// keepSession is a switch whose person asked to keep the agent's session.
	// With Resume it goes on under the new account, and Handoff is for the
	// fresh run that follows when it cannot.
	keepSession bool
	// switchStart is set only by SwitchTask while its o.switching guard is
	// held.
	switchStart bool
	// began, if set, is called once the new run is recorded: from there the
	// start goes on for as long as it takes, and the task shows how.
	began func()
}

// StartOptions are the caller's choices for a manual start.
type StartOptions struct {
	// Force starts a queued task even though the plan usage of its account is
	// exhausted. Without it such a start is refused with UsageExhaustedError.
	// It never bypasses the queue's slot limits.
	Force bool `json:"force"`
}

// StartTask creates a new run (workspace + pane + agent) for a task and
// submits its initial prompt. It may revive a finished task, always in a fresh
// agent session.
func (o *Orchestrator) StartTask(ctx context.Context, taskID string) (*model.TaskView, error) {
	return o.StartTaskWithOptions(ctx, taskID, StartOptions{})
}

// StartTaskWithOptions is StartTask with the caller's options.
func (o *Orchestrator) StartTaskWithOptions(ctx context.Context, taskID string, in StartOptions) (*model.TaskView, error) {
	return o.startTask(ctx, taskID, startOptions{Force: in.Force})
}

// startTask stages a run.
func (o *Orchestrator) startTask(ctx context.Context, taskID string, opts startOptions) (*model.TaskView, error) {
	requireQueued := opts.RequireQueued
	h := o.client()
	gen := o.currentRuntimeGen()
	if o.startsRefused() {
		return nil, conflict("orchestrator is shutting down")
	}
	if o.runtimeChanging() {
		return nil, conflict("the runtime backend is changing; try again in a moment")
	}
	// Snapshot the durable status before the readiness wait. A Stop/MarkDone
	// that lands during the window must win; a manual retry of a task that was
	// already terminal is still allowed (the status does not change).
	before, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if before == nil {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	// A pause holds every new run in its scope, the scheduler's and a
	// manual start or retry alike. It is checked again when the attempt
	// registers, so a pause that lands during the readiness wait still wins.
	if err := o.pauseRefusal(ctx, before.ProjectID); err != nil {
		return nil, err
	}
	if h == nil {
		return nil, ErrUnavailable
	}
	// A pooled task is placed before its first start: by the queue, which
	// records it before it starts the task, or here when a person starts it
	// first, on the runner of its pool with the most free slots.
	if unplaced(*before) {
		if requireQueued {
			return nil, conflict("task %s has not been placed on a runner of its pool", taskID)
		}
		placed, err := o.placeForStart(ctx, *before, opts.Force)
		if err != nil {
			return nil, err
		}
		before = placed
	}
	// Manual start/retry never bypasses the queue limits: if every slot is in
	// use the caller gets a 409 queue_full. The scheduler path already holds a
	// reservation (RequireQueued), so it skips this check.
	if !requireQueued {
		if err := o.checkQueueLimits(ctx, taskID, before.RunnerID, before.RepoPath); err != nil {
			return nil, err
		}
	}
	// A manual start of a queued task respects the limit-aware queue: an
	// exhausted account refuses with usage_exhausted unless the caller forces
	// it. The scheduler already checked usage before admitting.
	if !requireQueued && before.Status == model.TaskQueued {
		now := time.Now()
		admission, err := o.costAdmission(ctx, before.ProjectID, now)
		if err != nil {
			return nil, err
		}
		modes, err := o.billingModes(ctx)
		if err != nil {
			return nil, err
		}
		if hold := o.costHold(ctx, admission, *before, modes.of(*before), now); hold != nil {
			return nil, &ProjectCostError{Hold: *hold}
		}
		// The memory gate holds only the queue: a person's start goes
		// ahead, forced or not, and is recorded as overriding it.
		memoryHeld := before.QueueHold != nil && before.QueueHold.Reason == model.QueueHoldMemoryPressure
		if opts.Force {
			if before.QueueHold != nil && (before.QueueHold.Reason == model.QueueHoldUsageExhausted || memoryHeld) {
				o.timeline(ctx, taskID, "", eventQueueHoldOverridden, holdPayload(before.QueueHold, nil))
			}
		} else if err := o.checkUsageHold(ctx, *before); err != nil {
			return nil, err
		} else if memoryHeld {
			o.timeline(ctx, taskID, "", eventQueueHoldOverridden, holdPayload(before.QueueHold, nil))
		}
	}
	// serve starts HTTP before the reconnecting herdr supervisor has reached a
	// session. A task created immediately can autostart into that window; wait
	// briefly instead of failing the run. This happens before the attempt is
	// registered so a concurrent Stop/MarkDone on the queued task is not
	// blocked, and a timeout leaves the task queued (nothing was staged).
	// A task on a remote runner needs that runner connected and asks
	// nothing a runner cannot do yet.
	if err := o.refuseRunnerStart(ctx, *before); err != nil {
		return nil, err
	}
	readyCtx, readyCancel := context.WithTimeout(ctx, startReadyTimeout)
	herdrErr := o.waitRuntimeReady(readyCtx, before.RunnerID)
	readyCancel()
	if herdrErr != nil {
		var offline *RunnerOfflineError
		if errors.As(herdrErr, &offline) {
			return nil, herdrErr
		}
		return nil, asUnavailable(fmt.Errorf("wait for herdr: %w", herdrErr))
	}

	o.mu.Lock()
	// BeginShutdown cancels only the attempts already registered, so the
	// refusal and the registration share o.mu: no attempt slips in after it.
	if o.closed || o.startsStopped {
		o.mu.Unlock()
		return nil, conflict("orchestrator is shutting down")
	}
	if o.runtimeSwitching {
		o.mu.Unlock()
		return nil, conflict("the runtime backend is changing; try again in a moment")
	}
	if o.runtimeGen != gen {
		o.mu.Unlock()
		return nil, conflict("the runtime backend changed; try again in a moment")
	}
	if _, ok := o.switching[taskID]; ok && !opts.switchStart {
		o.mu.Unlock()
		return nil, conflict("task %s is being switched to another subscription; try again in a moment", taskID)
	}
	if _, ok := o.active[taskID]; ok {
		o.mu.Unlock()
		return nil, conflict("task %s is already running", taskID)
	}
	if _, ok := o.starting[taskID]; ok {
		o.mu.Unlock()
		return nil, conflict("task %s is already starting", taskID)
	}
	if o.scratchpadCleaning[taskID] {
		o.mu.Unlock()
		return nil, conflict("task %s is being finalized; try starting it again in a moment", taskID)
	}
	if o.moving[taskID] {
		o.mu.Unlock()
		return nil, conflict("task %s is being moved to another machine; it starts there once its branch has arrived", taskID)
	}
	if p := o.pausedFor(before.ProjectID); p != nil {
		o.mu.Unlock()
		return nil, o.pausedError(ctx, *p)
	}
	actx, cancel := context.WithCancel(ctx)
	att := &startAttempt{cancel: cancel, repo: slotKey(before.RunnerID, before.RepoPath), switching: opts.switchStart}
	o.startingWG.Add(1)
	o.starting[taskID] = att
	o.mu.Unlock()
	defer func() {
		cancel()
		o.mu.Lock()
		if o.starting[taskID] == att {
			delete(o.starting, taskID)
		}
		o.mu.Unlock()
		o.startingWG.Done()
	}()
	// Re-check now that this attempt is registered. Two concurrent manual
	// starts that both passed the first check cannot both take the last slot.
	if !requireQueued {
		if err := o.checkQueueLimits(ctx, taskID, before.RunnerID, before.RepoPath); err != nil {
			return nil, err
		}
	}

	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	if before.Status != task.Status {
		// A Stop/MarkDone (or another terminal action) landed while we waited
		// for herdr. Never revive it from this call.
		return nil, conflict("task %s changed to %s while waiting for herdr", taskID, task.Status)
	}
	if before.RunnerID != task.RunnerID || before.RepoPath != task.RepoPath {
		// A move landed meanwhile: the checks above were for the machine
		// the task has left.
		return nil, conflict("task %s moved to another machine while waiting to start; start it again", taskID)
	}
	if !canStartAttempt(task.Status, requireQueued) {
		if requireQueued {
			return nil, conflict("task %s is no longer queued (state %s)", taskID, task.Status)
		}
		return nil, conflict("task %s is in state %s", taskID, task.Status)
	}
	if o.startCheck(taskID, att) != startIntentNone {
		return o.cancelStart(ctx, taskID, "")
	}

	runs, err := o.st.ListRuns(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if err := o.adoptClaudeFolder(ctx, task, runs); err != nil {
		return nil, fmt.Errorf("the folder of the task's Claude account: %w", err)
	}
	now := time.Now().UTC()
	resumeFrom := o.resumeCandidateFor(*task, runs, opts)
	homeChanged := false
	if resumeFrom != nil && o.runHomeChanges(ctx, *task, *resumeFrom) {
		// The conversation is in a home the new run does not have.
		resumeFrom, homeChanged = nil, true
	}
	// A retry whose latest session never got a turn starts fresh; the
	// timeline says why it did not resume.
	resumeSkipped := opts.Resume && resumeFrom == nil && task.Status.Terminal() && len(runs) > 0 &&
		o.canResume(task.AgentKind, runs[len(runs)-1])
	var previous *model.Run
	if len(runs) > 0 {
		previous = &runs[len(runs)-1]
	}
	run := o.newStartRun(*task, len(runs)+1, previous, resumeFrom, now)
	switchRetried := false
	if resumeFrom == nil {
		// The first fresh start after a move hands its agent the
		// conversation so far (task_move.go).
		run.Handoff = cmp.Or(o.questionHandoff(ctx, *task, runs), moveHandoff(runs))
		if run.Handoff == "" && opts.Resume && !opts.switchStart && previous != nil && ranElsewhere(*task, *previous) {
			// The switch went through but its start was refused.
			run.Handoff = o.retriedSwitchHandoff(ctx, *task, runs)
			switchRetried = true
		}
	}
	if homeChanged && run.Handoff == "" {
		run.Handoff = o.renderHomeHandoff(ctx, *task, runs)
	}
	if task.IsQuestion() {
		// What it has to leave unchanged is the checkout as it is now, not
		// as an earlier attempt found it.
		run.BaseTree = ""
	}
	if opts.Handoff != "" {
		// A switch hands over the conversation with its own wording.
		run.Handoff = opts.Handoff
	}
	if opts.keepSession && run.Resumed {
		// Unlike a retry, the agent is told to go on once it is ready.
		run.PromptDeliveryID = ""
	}
	if err := o.startCreateRun(ctx, *task, att, &run); err != nil {
		if errors.Is(err, errStartCancelled) {
			return o.cancelStart(ctx, taskID, "")
		}
		return nil, err
	}
	if opts.began != nil {
		opts.began()
	}
	// Reaching a new run clears a marker set by the run that could not
	// continue. This runs outside o.mu: clearUsageLimited takes holdMu, whose
	// order is holdMu -> mu.
	o.clearUsageLimited(ctx, taskID, "started")
	// A new attempt kills checks still running against the old one; they run
	// again when its first turn settles into review.
	o.cancelChecks(taskID, errChecksNewAttempt)
	// A new attempt invalidates the previous human sign-off. The criteria
	// snapshot stays; only the check rows are cleared.
	if len(task.Rubric) > 0 {
		if err := o.st.ResetRubricChecks(ctx, taskID); err != nil {
			o.log.Warn("reset rubric checks", "task", taskID, "err", err)
		}
	}
	task.Status = model.TaskStarting
	task.Error = ""
	task.UpdatedAt = now
	if o.startCheck(taskID, att) != startIntentNone {
		return o.cancelStart(ctx, taskID, "")
	}

	if err := o.questionRefusal(*task); err != nil {
		// Every start of a question passes here, so none runs with more
		// than reading. It fails rather than wait in the queue forever.
		return o.failStart(ctx, task, run, att, err.Error(), err)
	}

	// What the run may reach is settled once, here: every step below works
	// from the recipe stored with the run. Nil in a project without the
	// sandbox.
	recipe, note, err := o.runSandbox(ctx, *task, run)
	if err == nil && resumeFrom != nil && recipe.HomeShared() != resumeFrom.Sandbox.HomeShared() {
		err = errors.New("the task's home changed while it was starting; start it again")
	}
	if err == nil && recipe != nil {
		run.Sandbox = recipe
		err = o.startSetSandbox(ctx, taskID, att, run.ID, recipe)
	}
	if err == nil && note != nil {
		// Kept with the run: its task shows it whatever the project does later.
		run.HostNote = note
		err = o.startWrite(taskID, att, func() error { return o.st.SetRunHostNote(ctx, run.ID, note) })
	}
	if err != nil {
		if errors.Is(err, errStartCancelled) {
			return o.cancelStart(ctx, taskID, "")
		}
		return o.failStart(ctx, task, run, att, err.Error(), err)
	}

	// No workspace is created before this step. prepareWorktree removes a
	// newly created checkout if cancellation or a failed path write wins before
	// its path is recorded, and a later attempt can adopt a clean checkout left
	// by a process crash.
	if err := o.prepareWorktree(actx, task, &run, att); err != nil {
		if errors.Is(err, errStartCancelled) {
			return o.cancelStart(ctx, taskID, "")
		}
		return o.failStart(ctx, task, run, att, "create worktree: "+err.Error(),
			fmt.Errorf("create worktree: %w", err))
	}
	// A branch switch of the shared checkout that passed its busy check before
	// this run was recorded as starting finishes first, so the agent never
	// starts while git rewrites the files under it (SwitchProjectBranch).
	if run.WorktreePath == "" {
		o.switchMu.Lock()
		o.switchMu.Unlock()
	}
	// A shared checkout is snapshotted before the agent can change it, so the
	// Changes view has a base. A failure only costs the diff, never the start.
	o.snapshotCheckout(actx, *task, &run, att)
	// The branch the shared checkout is on is what a merge of this task's work
	// starts from; it is read again when the turn settles.
	o.recordCheckoutBranch(actx, *task, &run)
	o.recordQuestionSource(actx, *task, run)
	if o.startCheck(taskID, att) != startIntentNone {
		return o.cancelStart(ctx, taskID, "")
	}
	// The machine the launch is prepared on: this one, or the task's runner
	// (host.go). A runner of an older build has no machine operations: its
	// runs go without a wrapper and connections, which the timeline says.
	mh, legacy, err := o.launchHost(*task)
	if err != nil {
		return o.failStart(ctx, task, run, att, err.Error(), err)
	}

	var pane *herdr.Pane
	var ready *herdr.Agent
	var readyErr error // the agent's readiness, from waitAgentReady
	fallback := false
	for {
		// The run's own view of the machine: its home can be the task's own,
		// and with bubblewrap its CLI runs inside the sandbox (forRun).
		mh = mh.forRun(run)
		// The model: a family the task chose becomes one version here, when
		// the run starts and on the machine it starts on. launch is the task
		// as this attempt runs it; the task keeps its choice.
		if err := o.resolveRunModel(actx, mh, legacy, *task, att, &run); err != nil {
			if errors.Is(err, errStartCancelled) || o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
				return o.cancelStart(ctx, taskID, "")
			}
			return o.failStart(ctx, task, run, att, "select model: "+err.Error(), fmt.Errorf("select model: %w", err))
		}
		launch := *task
		launch.AgentModel = run.AgentModel

		// Claude Code without its terminal app starts a repository's hooks
		// and MCP servers unasked. Where it would ask the person about them
		// first, the run uses the terminal app, which does.
		if run.Transport == model.TransportStreamJSON {
			if asks := o.claudeAsksFirst(actx, mh, launch, run); asks != nil {
				run.Transport = ""
				if err := o.st.SetRunTransport(ctx, run.ID, ""); err != nil {
					return o.failStart(ctx, task, run, att, "choose the terminal app: "+err.Error(), err)
				}
				o.appendRunStatus(ctx, taskID, run.ID, *asks, nil)
			}
		}

		// Every attempt gets its own transient scope and wrapper: a fallback
		// creates a new run id, so its unit cannot collide with the one whose
		// start just failed.
		scope, err := o.prepareRunScope(actx, mh, launch, run)
		if err != nil {
			if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
				return o.cancelStart(ctx, taskID, "")
			}
			return o.failStart(ctx, task, run, att, err.Error(), err)
		}
		// The sign-in Delta Agent holds for the task's account, the same in
		// every runtime (agent_logins.go). One that cannot be opened fails
		// the start rather than run on another account's sign-in.
		login, err := o.runAgentLogin(actx, launch, run)
		if err != nil {
			if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
				return o.cancelStart(ctx, taskID, "")
			}
			return o.failStart(ctx, task, run, att, "sign-in: "+err.Error(), fmt.Errorf("sign-in: %w", err))
		}
		event := map[string]any{
			"attempt": run.Attempt, "agent": run.AgentKind, "resumed": run.Resumed,
		}
		if login != nil {
			// The method only: the credential never reaches the timeline.
			event["held_login"] = login.method
			if len(login.providers) > 0 {
				event["held_providers"] = login.providers
			}
		}
		if scope != nil && scope.Unit != "" {
			event["scope"] = scope.Unit
		}
		if scope != nil && (scope.Bound == boundCgroup || scope.Bound == boundRanks) {
			// No systemd scope: Delta Agent's own cgroup, or OOM ranks alone
			// (taskcgroup.go). The wrapper falls back to ranks when it
			// cannot make or join the cgroup.
			event["scope_kind"] = string(scope.Bound)
		}
		if scope != nil && scope.Agent != nil {
			event["agent_user"] = scope.Agent.Name
		}
		if scope != nil && scope.Container != nil {
			event["container"] = scope.Container.Name
			event["image"] = scope.Container.Plan.Image
			event["image_source"] = scope.Container.Plan.Kind
			if scope.Container.Plan.Definition != "" {
				event["devcontainer"] = scope.Container.Plan.Definition
			}
			event["runtime"] = scope.Container.Runtime.Name
			if scope.Container.SandboxProfile != "" {
				event["container_sandbox"] = true
			}
			if scope.Container.Recipe != nil {
				event["sandbox"] = scope.Container.Recipe.Mode
			}
			if scope.Container.Runner != nil && scope.Container.RunnerGateway {
				event["container_gateway"] = o.runnerRecipePolicy(scope.Container.Runner, scope.Container.Recipe).Network
				if scope.Container.RunnerRelay != "" {
					event["container_relay"] = scope.Container.RunnerRelay
				}
			}
			if gw := scope.Container.Gateway; gw != nil {
				event["container_gateway"] = gw.mode
				if gw.transport == container.TransportRelay {
					event["container_relay"] = o.gatewayRelayName(gw.key)
				}
			}
		}
		if scope != nil && scope.Box != nil {
			event["sandbox"] = scope.Box.Recipe.Mode
			event["sandbox_engine"] = "bubblewrap"
		}
		if fallback {
			event["fallback"] = true
		} else if resumeSkipped {
			event["resume_skipped"] = "no_conversation"
			if homeChanged {
				event["resume_skipped"] = "other_home"
				o.appendRunStatus(ctx, taskID, run.ID, msgHomeChanged, nil)
			}
		}
		if run.Handoff != "" && !run.Resumed {
			// A fresh agent after a move or switch: its brief carries the
			// conversation so far.
			event["handoff"] = true
		}
		if opts.switchStart {
			event["switched"] = true
			event["from"] = opts.SwitchFrom
			event["to"] = opts.SwitchTo
		}
		if run.AgentModel != "" {
			event["model"] = run.AgentModel
		}
		if run.AgentModelChoice != "" {
			event["model_choice"] = run.AgentModelChoice
		}
		if task.AgentEffort != "" {
			event["effort"] = task.AgentEffort
		}
		if task.PlatformCore != "" {
			// Where the run's agent finds the core: its system prompt or
			// the head of its brief.
			event["platform_core"] = map[bool]string{true: "system_prompt", false: "brief"}[coreInSystemPrompt(launch, run)]
		}
		if w := o.compactionWindow(launch, run); w > 0 {
			// The window the agent is held under: the task's, else the
			// default.
			event["autocompact_tokens"] = w
		}
		if run.PermissionMode != "" {
			event["permission"] = run.PermissionMode
		}
		if run.Transport != "" {
			event["transport"] = run.Transport
		}
		o.timeline(ctx, taskID, run.ID, "run.starting", event)
		if run.Handoff != "" {
			// The conversation shows the latest run only: say on this one
			// where it starts and what its agent was given.
			switch args := (i18n.Args{"from": opts.SwitchFrom, "to": opts.SwitchTo}); {
			case keepsSession(run):
				o.appendRunStatus(ctx, taskID, run.ID, msgSwitchedKept, args)
			case opts.keepSession, switchRetried, previous != nil && sessionNotTaken(*previous):
				o.appendRunStatus(ctx, taskID, run.ID, msgSessionNotKept, nil)
			case opts.switchStart:
				o.appendRunStatus(ctx, taskID, run.ID, msgSwitchedStart, args)
			case task.IsQuestion() && task.Question.Pending != "":
				o.appendRunStatus(ctx, taskID, run.ID, msgQuestionNext, nil)
			default:
				o.appendRunStatus(ctx, taskID, run.ID, msgMovedStart, i18n.Args{"machine": o.machineName(ctx, task.RunnerID)})
			}
		}

		// Guides and referenced artifacts go into the working directory before
		// the agent can look for them. Inside the loop so a resume that falls
		// back to a fresh run still exports the brief's references.
		// A question publishes nothing, so nothing is written where it reads.
		if !task.IsQuestion() {
			o.prepareArtifactWorkspace(actx, launch, run)
		}
		o.noteContextTrim(ctx, launch, run)
		// A separate agent user reaches only what is granted to it: the
		// workspace, its git directory and the path down to them.
		if scope != nil && scope.Agent != nil {
			if err := o.prepareAgentAccess(actx, mh, scope.Agent, workspaceCwd(launch, run)); err != nil {
				if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
					return o.cancelStart(ctx, taskID, "")
				}
				return o.failStart(ctx, task, run, att, "grant agent user access: "+err.Error(),
					fmt.Errorf("grant agent user access: %w", err))
			}
		}
		// A container's image is built or pulled before the agent is typed:
		// the first build takes minutes, longer than an agent may take to
		// start.
		if scope != nil && scope.Container != nil {
			if err := o.ensureContainerImage(actx, taskID, run.ID, scope.Container); err != nil {
				if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
					return o.cancelStart(ctx, taskID, "")
				}
				return o.failStart(ctx, task, run, att, "container image: "+err.Error(),
					fmt.Errorf("container image: %w", err))
			}
			// An agent that sandboxes its commands (Claude in Sandboxed,
			// Codex in every mode but Full auto) would otherwise start and
			// then fail every command when its sandbox cannot run in the
			// container.
			if err := o.ensureContainerSandbox(actx, scope.Container); err != nil {
				if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
					return o.cancelStart(ctx, taskID, "")
				}
				return o.failStart(ctx, task, run, att, "container sandbox: "+err.Error(),
					fmt.Errorf("container sandbox: %w", err))
			}
			// The relay to the run's gateway needs socat in the image and
			// a socket the container can reach. On the allowlist network
			// the gateway is the agent's only way out, its model API
			// included.
			if err := o.ensureContainerGateway(actx, taskID, run.ID, scope.Container); err != nil {
				if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
					return o.cancelStart(ctx, taskID, "")
				}
				return o.failStart(ctx, task, run, att, "container gateway: "+err.Error(),
					fmt.Errorf("container gateway: %w", err))
			}
			// Late, as an image build takes minutes in which the person may
			// use Git: the container mounts what is there when it starts.
			// In the sandbox it mounts a Git folder of the task's own, and
			// nothing of the repository that Git on the host could replace.
			if run.Sandbox == nil {
				o.noteGitMounts(actx, mh, run, workspaceCwd(launch, run))
			}
		}

		// The same proof for a bubblewrap sandbox: it starts, its gateway
		// answers and the CLI is there.
		if scope != nil && scope.Box != nil {
			if err := o.ensureBox(actx, scope.Box); err != nil {
				if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
					return o.cancelStart(ctx, taskID, "")
				}
				return o.failStart(ctx, task, run, att, "sandbox: "+err.Error(), fmt.Errorf("sandbox: %w", err))
			}
		}

		// Claude's and OpenCode's Delta Agent core is a file their launch names:
		// without it Claude would exit at start and OpenCode would find no
		// instructions, so a failed write fails here.
		if err := o.prepareCore(actx, launch, run); err != nil {
			if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
				return o.cancelStart(ctx, taskID, "")
			}
			return o.failStart(ctx, task, run, att, "write the Delta Agent core: "+err.Error(),
				fmt.Errorf("write the Delta Agent core: %w", err))
		}
		// Resolve the launch arguments before the workspace exists: an
		// opencode run with a model needs its session created first, and a
		// failure here leaves nothing to tear down.
		args, err := o.launchArgs(actx, launch, &run)
		if err != nil {
			if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
				return o.cancelStart(ctx, taskID, "")
			}
			if refused := (*StartRefusedError)(nil); errors.As(err, &refused) {
				return o.failStart(ctx, task, run, att, err.Error(), err)
			}
			return o.failStart(ctx, task, run, att, "select model: "+err.Error(),
				fmt.Errorf("select model: %w", err))
		}
		if keepsSession(run) {
			run.AgentSessionID = newSessionUUID()
			args = forkArgs(args, run.AgentSessionID)
		}
		// The project's connections reach the agent as an MCP config: a flag
		// or an env var naming a private file, and for Codex env-backed -c
		// overrides. A connection that cannot be delivered is skipped and
		// noted on the timeline; it never fails the start.
		var conns runConnections
		if legacy {
			// An older runner writes no MCP config: its runs go without
			// connections, which the timeline says (runnerStartSkips).
			o.runnerStartSkips(actx, launch, run)
		} else if !task.IsQuestion() {
			// A connection can change things outside the checkout, where no
			// read-only mode reaches.
			conns = o.prepareConnectionsOn(actx, mh, launch, run)
		}
		args = append(args, conns.args...)
		// The permission mode maps onto the CLI's own flags (and, for
		// OpenCode, an inline config). A resumed Claude session is passed its
		// mode again; it would otherwise restore the one it ended in.
		perm := o.runPermissionLaunch(run)
		if perm.Args, err = o.keepAgyRules(actx, mh, run, perm.Args); err != nil {
			if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
				return o.cancelStart(ctx, taskID, "")
			}
			return o.failStart(ctx, task, run, att, "agent settings: "+err.Error(), fmt.Errorf("agent settings: %w", err))
		}
		perm = agyToolsLaunch(perm, run)
		args = append(args, perm.Args...)
		// Claude's MCP approvals name no tool: a hook records each MCP call
		// so that a rule for some of a server's tools can answer them
		// (claude_tool_hook.go).
		// Claude Code reads only the last --settings, so what else a run
		// sets joins the hook's file or the mode's JSON: the apiKeyHelper
		// that names a held API key's variable, and the status line that
		// reports plan usage (claude_run_usage.go).
		settings := map[string]any{}
		if login != nil {
			maps.Copy(settings, login.settings)
		}
		if o.skipsClaudeWarning(actx, run) {
			settings[claudeSkipWarning] = true
		}
		if !legacy {
			// Both write their files on the agent's machine.
			if line := o.claudeStatusLineSetting(actx, mh, launch, run, login); line != nil {
				settings["statusLine"] = line
			}
			if hook := o.claudeToolHookArgsOn(actx, mh, run, settings); len(hook) > 0 {
				args, settings = append(args, hook...), nil
			}
		}
		if want := o.wantedTransport(run.AgentKind); run.RunnerID != "" && want != "" && want != model.TransportACP && !runnerBridges(o.runnerConn(run.RunnerID), want) {
			o.appendRunStatus(ctx, taskID, run.ID, msgAppServerRunner, i18n.Args{"agent": o.bridgeAgentOf(want, run.AgentKind).name()})
		}
		if line, ok := runPermissionStatus(run); ok {
			o.appendStatusLine(ctx, taskID, run.ID, line)
		}
		if args, err = withClaudeSettings(args, settings); err != nil {
			if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
				return o.cancelStart(ctx, taskID, "")
			}
			return o.failStart(ctx, task, run, att, "agent settings: "+err.Error(), fmt.Errorf("agent settings: %w", err))
		}
		// The agent gets its own task-scoped credential, never the
		// operator's: the API refuses the human gates to it. A fallback to a
		// fresh agent issues a new one, which retires the previous token.
		apiToken, err := o.issueRunToken(actx, run.ID)
		if err != nil {
			if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
				return o.cancelStart(ctx, taskID, "")
			}
			return o.failStart(ctx, task, run, att, "issue API token: "+err.Error(),
				fmt.Errorf("issue API token: %w", err))
		}
		if scope != nil {
			// A runner's gateway admits this run's token only.
			if err := o.admitRunnerGatewayToken(actx, launch, run, scope.Container, apiToken); err != nil {
				if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
					return o.cancelStart(ctx, taskID, "")
				}
				return o.failStart(ctx, task, run, att, "container gateway: "+err.Error(),
					fmt.Errorf("container gateway: %w", err))
			}
		}
		env, err := o.runAgentEnvOn(actx, mh, launch, run, apiToken, login.signsInAccount())
		if err != nil {
			if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
				return o.cancelStart(ctx, taskID, "")
			}
			return o.failStart(ctx, task, run, att, err.Error(), err)
		}
		if scope != nil && scope.Container != nil && scope.Container.APIURL != "" {
			// Inside the container the API is the run's gateway, reached
			// through the relay on the container's loopback.
			env[envPlatformURL] = scope.Container.APIURL
		}
		if scope != nil && scope.Box != nil {
			env[envPlatformURL] = scope.Box.APIURL
		}
		for k, v := range conns.env {
			if _, taken := env[k]; !taken {
				env[k] = v
			}
		}
		for k, v := range perm.Env {
			env[k] = v
		}
		if conns.opencodeServers != "" {
			env[envOpenCodeConfigContent] = opencodeGatewayConfig(env[envOpenCodeConfigContent], conns)
		}
		if run.Transport == model.TransportStreamJSON {
			env[envClaudeStates] = "1"
		}
		if w := o.compactionWindow(launch, run); w > 0 {
			switch run.AgentKind {
			case transcript.AgentClaude:
				// Beside --autocompact: Claude Code ranks this variable
				// above any window in settings, so one inherited from the
				// operator's shell cannot lift the run past the ceiling.
				env[envClaudeCompactWindow] = fmt.Sprint(w)
			case transcript.AgentOpenCode:
				// OpenCode takes its window in its inline config, for the
				// model its session runs.
				if ref, ok := o.opencodeRunModel(actx, mh, legacy, launch, run); ok {
					env[envOpenCodeConfigContent] = opencodeWindowConfig(env[envOpenCodeConfigContent], ref.ProviderID, ref.ID, w)
				}
			}
		}
		if run.AgentKind == transcript.AgentOpenCode && coreInSystemPrompt(launch, run) {
			// OpenCode takes the core as an instructions file, relative to the
			// workspace where prepareCore wrote it.
			env[envOpenCodeConfigContent] = opencodeCoreConfig(env[envOpenCodeConfigContent], platformCoreFile)
		}
		if login != nil {
			// By value in the workspace environment only: a container or
			// the agent user receives the names (DELTA_AGENT_AGENT_ENV below).
			for k, v := range login.env {
				env[k] = v
			}
		}
		if run.AgentKind == transcript.AgentClaude && !legacy && (login != nil || inClaudeHomeAccounts(env[claudeConfigDirEnvName])) {
			if err := o.seedClaudeOnboardingOn(actx, mh, o.claudeRunConfigFileOn(mh, env)); err != nil {
				o.log.Warn("mark claude onboarding done", "task", taskID, "err", err)
			}
		}
		if scope != nil {
			// The wrapper directory must be first even before the shell's rc
			// files run; installTaskScopePath refreshes it afterwards for a rc
			// that prepends the real agent directory.
			env["PATH"] = scope.PathEnv(mh.getenv("PATH"))
			if scope.Unit != "" {
				env[envPlatformTaskScope] = scope.Unit
			}
			if scope.Agent != nil || scope.Container != nil || scope.Box != nil {
				env[envPlatformAgentEnv] = agentEnvList(env)
			}
		}

		ws, createdPane, err := o.client().WorkspaceCreateOn(actx, task.RunnerID, herdr.WorkspaceCreateParams{
			Cwd:   workspaceCwd(launch, run),
			Label: WorkspaceLabel(taskID),
			Focus: false,
			Env:   env,
		})
		if err != nil {
			if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
				return o.cancelStart(ctx, taskID, "")
			}
			return o.failStart(ctx, task, run, att, fmt.Sprintf("create workspace: %v", err),
				fmt.Errorf("create workspace: %w", err))
		}
		pane = createdPane
		run.WorkspaceID = ws.WorkspaceID
		run.PaneID = pane.PaneID
		if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
			return o.cancelStart(ctx, taskID, run.WorkspaceID)
		}
		if err := o.startUpdateRun(ctx, taskID, att, run); err != nil {
			if errors.Is(err, errStartCancelled) {
				return o.cancelStart(ctx, taskID, run.WorkspaceID)
			}
			return o.failStart(ctx, task, run, att, "save workspace: "+err.Error(), err)
		}

		// Put the task's wrapper first on the shell PATH after the shell's rc
		// files ran, then clear an alias or function that would shadow the
		// binary herdr is about to type. A scoped run must not be
		// bypassed by either; without a scope only the account wrapper matters.
		if scope != nil {
			if err := o.installTaskScopePath(actx, taskID, pane.PaneID, scope.Dir); err != nil && scope.failClosed() {
				// Without the wrapper first on PATH herdr would start the
				// operator's own binary as the operator, on the host.
				if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
					return o.cancelStart(ctx, taskID, run.WorkspaceID)
				}
				what := "agent user wrapper"
				if scope.Container != nil {
					what = "container wrapper"
				} else if scope.Box != nil {
					what = "sandbox wrapper"
				}
				return o.failStart(ctx, task, run, att, what+": "+err.Error(),
					fmt.Errorf("%s: %w", what, err))
			}
		}
		// A run on a Claude account (a Claude run, or OpenCode on Claude
		// Agent, whose Claude Code inherits the pane's environment) whose
		// env names no config directory (the default account) also drops
		// one the pane inherited.
		onClaude := runsOnClaudeAccount(run.AgentKind, launch.AgentModel)
		if scope != nil || onClaude {
			_, setsConfigDir := env["CLAUDE_CONFIG_DIR"]
			clearConfigDir := onClaude && !setsConfigDir
			o.clearShellOverride(actx, taskID, mh, run.AgentKind, pane.PaneID, clearConfigDir)
		}

		startParams := herdr.AgentStartParams{
			Name:      run.AgentName,
			Kind:      run.AgentKind,
			PaneID:    pane.PaneID,
			TimeoutMS: int(agentStartTimeout / time.Millisecond),
			Args:      args,
		}
		if binary := o.agentStartBinary(run.AgentKind, scope); binary != run.AgentKind {
			startParams.Binary = binary
		}
		agent, err := o.routeOf(run.Transport).start(actx, agentLaunch{
			task: launch, run: run, host: mh, scope: scope, params: startParams, conns: conns,
			planUsage: login == nil || login.method == model.LoginOAuthToken,
			ownSignIn: login == nil,
		})
		if err != nil && run.Transport != "" && o.startCheck(taskID, att) == startIntentNone && actx.Err() == nil {
			// The reason is in the error, not on a screen that closes.
			why := o.maskerForTask(ctx, taskID).Mask(err.Error())
			o.timeline(ctx, taskID, run.ID, "agent.start_exited", map[string]any{
				"agent": run.AgentKind, "resumed": run.Resumed, "screen": why,
			})
			o.appendStatusLine(ctx, taskID, run.ID, startExitedStatus(run.Resumed, why))
		}
		if err == nil {
			if agent != nil {
				if sid := sessionID(*agent); sid != "" {
					run.AgentSessionID = sid
				}
			}
			if err := o.startUpdateRun(ctx, taskID, att, run); err != nil {
				if errors.Is(err, errStartCancelled) {
					return o.cancelStart(ctx, taskID, run.WorkspaceID)
				}
				return o.failStart(ctx, task, run, att, "save agent: "+err.Error(), err)
			}
			ready, readyErr = o.waitAgentReady(actx, pane.PaneID, agentReadyTimeout)
			if errors.Is(readyErr, errAgentExitedAtStart) && o.startCheck(taskID, att) == startIntentNone && actx.Err() == nil {
				// The CLI ended before it was ready. Keep what it printed:
				// the pane is closed below, and with it the only copy.
				screen := o.exitScreen(ctx, taskID, pane.PaneID)
				if isUsageLimitText(screen) {
					o.markUsageLimitedRun(ctx, taskID, run.ID, "start_exit", usageLimitSnippet(screen))
				}
				o.noteLimitAtStart(ctx, *task, run, screen)
				o.timeline(ctx, taskID, run.ID, "agent.start_exited", map[string]any{
					"agent": run.AgentKind, "resumed": run.Resumed, "screen": screen,
				})
				if screen != "" {
					o.appendStatusLine(ctx, taskID, run.ID, startExitedStatus(run.Resumed, screen))
				}
				if run.Resumed {
					// Most often the CLI has no such session: Claude prints
					// "No conversation found with session ID" and exits.
					err = readyErr
				}
			}
		}
		if err != nil {
			if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
				return o.cancelStart(ctx, taskID, run.WorkspaceID)
			}
			if run.Resumed {
				// The agent could not reattach (unknown session, not ready, or
				// it exited before it was ready). End this attempt with
				// resume_failed and fall back exactly once to a fresh start:
				// the next run is not resumed, so this branch cannot be
				// reached twice.
				o.closeWorkspaceBackground(run.WorkspaceID)
				if ferr := o.failRunAttempt(ctx, taskID, att, run, "resume_failed"); ferr != nil {
					if errors.Is(ferr, errStartCancelled) {
						return o.cancelStart(ctx, taskID, "")
					}
					// A second run on top of a still-open attempt would leave
					// two non-ended rows for one task. Fail the start instead;
					// the attempted update is repeated there.
					return o.failStart(ctx, task, run, att, "end resume attempt: "+ferr.Error(), ferr)
				}
				if o.startCheck(taskID, att) != startIntentNone {
					return o.cancelStart(ctx, taskID, "")
				}
				fallback = true
				failed := run
				run = o.newStartRun(*task, len(runs)+2, &failed, nil, time.Now().UTC())
				run.Handoff = cmp.Or(opts.Handoff, o.questionHandoff(ctx, *task, runs))
				run.Sandbox = recipe
				if err := o.startCreateRun(ctx, *task, att, &run); err != nil {
					if errors.Is(err, errStartCancelled) {
						return o.cancelStart(ctx, taskID, "")
					}
					// The replacement row was rolled back atomically. Close the
					// task on the already-ended failed attempt so it cannot sit
					// in starting forever without a run.
					return o.failStart(ctx, task, failed, att, "create run: "+err.Error(), err)
				}
				o.clearUsageLimited(ctx, taskID, "started")
				continue
			}
			return o.failStart(ctx, task, run, att, fmt.Sprintf("start agent: %v", err),
				fmt.Errorf("start agent: %w", err))
		}
		break
	}

	status := ""
	if ready != nil {
		status = ready.AgentStatus
		if sid := sessionID(*ready); sid != "" {
			run.AgentSessionID = sid
		}
	}
	if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
		return o.cancelStart(ctx, taskID, run.WorkspaceID)
	}
	if err := o.startUpdateRun(ctx, taskID, att, run); err != nil {
		if errors.Is(err, errStartCancelled) {
			return o.cancelStart(ctx, taskID, run.WorkspaceID)
		}
		return o.failStart(ctx, task, run, att, "save agent session: "+err.Error(), err)
	}
	o.timeline(ctx, taskID, run.ID, "agent.started", map[string]any{
		"agent": run.AgentKind, "pane": run.PaneID, "agent_name": run.AgentName,
		"agent_session": run.AgentSessionID, "status": status, "ready_error": errString(readyErr),
	})
	// The CLI's version is read beside the rest of the start: the probe is
	// cached, but its first run (or a container's) takes a moment.
	go o.recordAgentVersion(context.WithoutCancel(ctx), *task, run)

	// herdr reads OpenCode idle before its TUI takes input, and both runtimes
	// read its "Session location unavailable" screen idle (opencode_startup.go).
	if run.AgentKind == transcript.AgentOpenCode && (status == "idle" || status == "done") {
		if _, custom := o.conf().CustomAgent(run.AgentKind); !custom {
			stopped := func() bool { return o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil }
			switch err := o.awaitOpenCodeComposer(actx, taskID, run.ID, pane.PaneID, stopped); {
			case err == nil:
			case errors.Is(err, errOpenCodeLocation):
				o.closeWorkspaceBackground(run.WorkspaceID)
				reason := "agent_location_unavailable: " + err.Error()
				if !o.abortStart(context.WithoutCancel(ctx), task, run, att, reason) {
					o.settleCancelledStart(ctx, taskID, "")
				}
				return o.GetTask(ctx, taskID)
			case errors.Is(err, context.DeadlineExceeded):
				// The brief is typed as before; the stalled prompt recovery
				// covers a composer these rules did not recognise.
				o.timeline(ctx, taskID, run.ID, "agent.ready_unconfirmed", map[string]any{
					"agent": run.AgentKind, "waited": opencodeComposerTimeout.String(),
				})
			default:
				return o.cancelStart(ctx, taskID, run.WorkspaceID)
			}
		}
	}

	// A blocked agent is almost always a first-run dialog (folder trust,
	// onboarding). Park the task in needs_input and keep the initial prompt so
	// the first approval can deliver it.
	if status == "blocked" {
		if !o.attachStart(ctx, *task, run, pane.PaneID, att) {
			return o.cancelStart(ctx, taskID, run.WorkspaceID)
		}
		pending, dialog := o.readPending(actx, pane.PaneID, run.AgentKind)
		var ruleCandidate bool
		var unread map[string]any
		o.mu.Lock()
		if cur, ok := o.active[taskID]; ok && cur.run.ID == run.ID {
			// A resumed run never delivers the task prompt: the agent already
			// has the thread. A blocked first-run dialog on resume is still
			// handled by the normal approval path. One that keeps its session
			// in a switch is told to go on.
			if !run.Resumed || keepsSession(run) {
				cur.initialPrompt = runDeliveryPrompt(*task, run)
			}
			cur.pending = pending
			cur.dialog = dialog
			cur.askedLocked()
			cur.lastStatus = status
			ruleCandidate = ruleCandidateLocked(cur, dialog, true)
			unread = noteUnreadLocked(cur, pending, dialog)
		}
		o.mu.Unlock()
		if unread != nil {
			o.recordUnread(taskID, run.ID, unread)
		}
		// A request a rule allows is claimed before the transition below
		// notifies anyone of it, and answered once the task waits on it.
		var claim *ruleClaim
		outcome := ruleNone
		if ruleCandidate {
			claim, outcome = o.claimRule(taskID, run.ID, task.ProjectID, dialog, claimFresh)
		}
		if claim != nil {
			o.mu.Lock()
			if cur, ok := o.active[taskID]; ok && cur.run.ID == run.ID {
				cur.dialog = shownDialog(cur.dialog, dialog, claim)
				cur.askedLocked()
			}
			o.mu.Unlock()
		}
		if dialog == nil {
			// The dialog may still be drawing: read it again shortly.
			go o.capturePending(context.Background(), taskID, run.ID, pane.PaneID)
		}
		if o.startCheck(taskID, att) != startIntentNone {
			o.abortAttachedStart(ctx, taskID, run.ID)
			return o.GetTask(ctx, taskID)
		}
		if err := o.transition(taskID, model.TaskNeedsInput, model.RunNeedsInput, ""); err != nil {
			o.log.Debug("park blocked agent", "task", taskID, "err", err)
		}
		switch outcome {
		case ruleClaimed:
			o.startRuleAnswer(taskID, run.ID, claim)
		case ruleConfirming:
			o.confirmLater(taskID, run.ID, task.ProjectID, dialog)
		}
		// The dialog may have been answered in the terminal between the
		// readiness check and attach. Deliver the parked prompt now if so; a
		// later idle event covers the common case.
		if st, err := o.agentStatus(ctx, pane.PaneID); err == nil && (st == "idle" || st == "done") {
			o.maybeDeliverInitial(ctx, taskID)
		}
		o.timeline(ctx, taskID, run.ID, "agent.needs_setup", map[string]any{
			"status": status, "error": errString(readyErr),
		})
		return o.GetTask(ctx, taskID)
	}

	// Only a classified idle/done agent can take the initial prompt. An
	// unclassified or still-working agent past the hard timeout is failed with
	// agent_start_timeout; parking it in needs_input would leave a dialog that
	// no approval can answer. An agent that exited before it was ready fails
	// at once with agent_exited; agent.start_exited holds what it printed.
	if status != "idle" && status != "done" {
		o.closeWorkspaceBackground(run.WorkspaceID)
		reason := "agent_start_timeout"
		exited := errors.Is(readyErr, errAgentExitedAtStart)
		if exited {
			reason = "agent_exited"
		}
		if !o.abortStart(context.WithoutCancel(ctx), task, run, att, reason) {
			// A Stop/MarkDone landed after the last intent check. Its cancel is
			// already recorded; settle a still-starting task so it cannot stick.
			o.settleCancelledStart(ctx, taskID, "")
		}
		if !exited {
			o.timeline(ctx, taskID, run.ID, "agent.start_timeout", map[string]any{
				"status": status, "error": errString(readyErr), "timeout": agentReadyTimeout.String(),
			})
		}
		return o.GetTask(ctx, taskID)
	}

	if !o.attachStart(ctx, *task, run, pane.PaneID, att) {
		return o.cancelStart(ctx, taskID, run.WorkspaceID)
	}
	if o.startCheck(taskID, att) != startIntentNone {
		o.abortAttachedStart(ctx, taskID, run.ID)
		return o.GetTask(ctx, taskID)
	}
	// Record the launch classification for the warning banner. This attempt
	// owns the initial prompt from here on (attach may have seeded it), so a
	// racing idle event must not submit it a second time.
	o.mu.Lock()
	if cur, ok := o.active[taskID]; ok && cur.run.ID == run.ID {
		cur.lastStatus = status
	}
	o.mu.Unlock()

	if run.Resumed && !keepsSession(run) {
		// The agent already owns the conversation. Never resend the task
		// prompt: leave a visible status line and settle at review so the human
		// can send the next turn.
		o.appendStatusLine(ctx, taskID, run.ID, resumeStatusMessage(run.AgentSessionID))
		if o.startCheck(taskID, att) != startIntentNone {
			o.abortAttachedStart(ctx, taskID, run.ID)
			return o.GetTask(ctx, taskID)
		}
		// An attached agent that is ready has effectively resumed running; the
		// lifecycle table has no direct starting -> review edge.
		if err := o.transition(taskID, model.TaskRunning, model.RunRunning, ""); err != nil {
			o.log.Debug("resume: mark running", "task", taskID, "err", err)
		}
		if err := o.transition(taskID, model.TaskReview, model.RunRunning, ""); err != nil {
			o.log.Debug("resume: settle review", "task", taskID, "err", err)
		}
		return o.GetTask(ctx, taskID)
	}

	_, promptErr := o.deliverInitialPrompt(ctx, taskID, runDeliveryPrompt(*task, run))
	if promptErr != nil {
		if o.startCheck(taskID, att) != startIntentNone || actx.Err() != nil {
			o.abortAttachedStart(ctx, taskID, run.ID)
			return o.GetTask(ctx, taskID)
		}
		if errors.Is(promptErr, errUnreportedDialog) {
			// Parked in needs_input; the prompt is delivered once the
			// question is answered.
			return o.GetTask(ctx, taskID)
		}
		target := o.activeRunTarget(taskID, run.ID)
		if !o.markUsageLimitedFromScreen(ctx, taskID, run.ID, target, "screen") {
			o.markUsageLimitedFromStoredTranscript(ctx, taskID, run.ID, "transcript")
		}
		o.log.Error("initial prompt failed", "task", taskID, "err", promptErr)
		_ = o.transition(taskID, model.TaskFailed, model.RunEnded, "prompt: "+promptErr.Error())
		return o.GetTask(ctx, taskID)
	}
	if o.startCheck(taskID, att) != startIntentNone {
		o.abortAttachedStart(ctx, taskID, run.ID)
	}
	return o.GetTask(ctx, taskID)
}

// newStartRun builds the row for one start attempt. A resumed attempt inherits
// the previous run's agent session and usage, and records the resumed delivery
// marker so attach never seeds the original prompt. When worktrees are in use, a
// surviving previous checkout is reused: a resumed session needs its cwd, and a
// fresh attempt for the same task cannot create a second worktree at that path
// without losing uncommitted work.
func (o *Orchestrator) newStartRun(task model.Task, attempt int, previous, resumeFrom *model.Run, now time.Time) model.Run {
	agentKind, agentAccount := usageAccount(task)
	agentModel, modelChoice := runModelChoice(task, resumeFrom)
	run := model.Run{
		ID:             newID("run_"),
		TaskID:         task.ID,
		Attempt:        attempt,
		HerdrSession:   o.conf().RuntimeSession(),
		RunnerID:       task.RunnerID,
		AgentKind:      agentKind,
		AgentAccount:   agentAccount,
		Status:         model.RunStarting,
		StartedAt:      now,
		LastActivityAt: now,
		PermissionMode: permissionModeOf(task),
		Transport:      o.runTransport(task, agentKind),

		AgentModel:       agentModel,
		AgentModelChoice: modelChoice,
	}
	// A runner run's agent name is scoped like its pane: the name is a
	// target of agent.prompt, agent.read and the rest, and the router sends
	// such a call to the runtime the prefix names.
	run.AgentName = runnerScoped(task.RunnerID, agentName(task.Title, run.ID))
	if task.RunnerID != "" {
		run.HerdrSession = runnerSession(task.RunnerID)
	}
	if resumeFrom != nil {
		run.Resumed = true
		run.AgentSessionID = resumeFrom.AgentSessionID
		run.PromptDeliveryID = resumedDeliveryMarker
		// Usage is cumulative per agent session. Seed the new attempt from the
		// last report so a source that has not written yet reads as unchanged
		// instead of resetting the task to zero.
		if resumeFrom.Usage != nil {
			usage := *resumeFrom.Usage
			run.Usage = &usage
		}
	}
	// The checkout a move made for the task on its new machine is the one
	// to work in, whatever made the task's first one (a start target).
	reuseWorktree := resumeFrom != nil || o.taskWantsWorktree(task) ||
		(previous != nil && previous.ExitReason == model.RunExitMoved)
	if reuseWorktree && previous != nil && previous.WorktreePath != "" && previous.RunnerID == task.RunnerID {
		exists, err := o.checkoutExists(task, previous.WorktreePath)
		if err != nil || exists {
			// An inspection error is not proof that the checkout is gone. Keep
			// its recorded path so a resumed agent cannot silently fall back to
			// the base checkout; prepareWorktree re-inspects it and fails the
			// start before any workspace exists if it is still unusable. The
			// retained checkout is deliberately recorded on both runs: the old
			// row preserves attempt history, while this new row owns the current
			// task/worktree linkage used by diff, merge and cleanup.
			run.WorktreePath = previous.WorktreePath
			run.Branch = previous.Branch
			run.BaseCommit = previous.BaseCommit
			run.BaseBranch = previous.BaseBranch
			run.PRURL = previous.PRURL
		}
	}
	// The checkout snapshot belongs to the task, not the attempt: every later
	// run diffs against the state before the first agent touched anything.
	if run.WorktreePath == "" && previous != nil && previous.RunnerID == task.RunnerID {
		run.BaseTree = previous.BaseTree
	}
	return run
}

// Environment variables every run receives so the agent can reach Delta Agent's
// HTTP API through the delta-agent-automation-protocol skill. DELTA_AGENT_TOKEN is
// the run's own task-scoped credential (see issueRunToken), set whether or not
// the operator configured auth, so the API can tell an agent's requests from
// the human's and refuse it the human gates.
const (
	envPlatformURL       = "DELTA_AGENT_URL"
	envPlatformToken     = "DELTA_AGENT_TOKEN"
	envPlatformProject   = "DELTA_AGENT_PROJECT_ID"
	envPlatformTask      = "DELTA_AGENT_TASK_ID"
	envPlatformTaskScope = "DELTA_AGENT_TASK_SCOPE"
)

// runAgentEnv is the environment the workspace shell receives before the agent
// starts: the Delta Agent API coordinates and the run's token for every agent
// kind, and for a run on an added Claude account (a Claude run, or OpenCode
// on Claude Agent) CLAUDE_CONFIG_DIR so that account's credentials, settings
// and transcripts are used. The default account normally gets no
// CLAUDE_CONFIG_DIR; see claudeConfigDirEnv.
func (o *Orchestrator) runAgentEnv(task model.Task, run model.Run, runToken string) map[string]string {
	if task.RunnerID != "" {
		// An agent on a runner reaches the API where the runner reached
		// the server, and runs with the runner's own default config: an
		// added account applies through the sign-in Delta Agent holds.
		return platformAPIEnv(o.runnerAPIURL(task.RunnerID), runToken, task)
	}
	env := platformAPIEnv(o.platformBaseURL(), runToken, task)
	if o.runHome(run) != "" {
		// A separate agent user, a container or a sandbox runs with its own
		// config; the operator's account directories are not readable to it. The
		// account applies through its folder there (claudeHomeAccountEnv) or the
		// sign-in Delta Agent holds for it, which the start adds
		// (runAgentLogin).
		return env
	}
	if dir := claudeConfigDirEnv(task, run); dir != "" {
		env["CLAUDE_CONFIG_DIR"] = dir
	}
	return env
}

// runAgentEnvOn is runAgentEnv for a run on the machine h (nil for a runner
// without machine operations). On a runner the agent reaches the API where
// the runner reached the server, and a Claude run on an added account uses
// that account's folder on the runner (runnerClaudeConfigDir): one the
// runner has not signed in fails the start, unless Delta Agent holds the
// account's sign-in (held), which then applies to the runner's default
// configuration as before. In a container, in the sandbox or as the agent
// user, on either machine, the account uses its folder in that home (claudeHomeAccountEnv).
func (o *Orchestrator) runAgentEnvOn(ctx context.Context, h *host, task model.Task, run model.Run, runToken string, held bool) (map[string]string, error) {
	own, err := o.claudeHomeAccountEnv(ctx, h, task, run, held)
	if err != nil {
		return nil, err
	}
	env := o.runAgentEnv(task, run, runToken)
	if own != "" {
		env[claudeConfigDirEnvName] = own
	}
	if task.RunnerID == "" || h == nil || h.readHome() != "" {
		// An older runner runs with its own default config; a held sign-in
		// still applies.
		return env, nil
	}
	dir, err := o.runnerClaudeConfigDir(ctx, h, task, run)
	if err != nil {
		return nil, err
	}
	if dir == "" && !held && claudeConfigDirEnv(task, run) != "" {
		account := claudeAccountID(task)
		return nil, fmt.Errorf("Claude account %s is not signed in on runner %s (no %s there): run `%s` on the runner, "+
			"or store an API key under Settings › Subscriptions › Advanced",
			account, o.runnerName(ctx, task.RunnerID), h.claudeAccountDir(task.AgentConfigDir),
			claudeLoginCommand(*o.conf(), account, h.claudeAccountDir(task.AgentConfigDir)))
	}
	if dir != "" {
		env[claudeConfigDirEnvName] = dir
	}
	return env, nil
}

// runnerClaudeConfigDir is the folder of a Claude run's added account on
// the runner h: the account's folder on the server, which under the
// server's home is the same path under the runner's home (~/.claude-work on
// either machine). It is "" for the default account, for an agent user or
// container (their own default config), and when the runner has no such
// folder.
func (o *Orchestrator) runnerClaudeConfigDir(ctx context.Context, h *host, task model.Task, run model.Run) (string, error) {
	if h == nil || !h.remote() || h.readHome() != "" {
		return "", nil
	}
	if claudeConfigDirEnv(task, run) == "" {
		return "", nil
	}
	if claudeAccountID(task) == DefaultClaudeAccountID {
		return "", nil
	}
	dir := h.claudeAccountDir(task.AgentConfigDir)
	if dir == "" {
		return "", nil
	}
	st, err := h.stat(ctx, dir)
	if err != nil {
		return "", fmt.Errorf("Claude account folder %s: %w", dir, err)
	}
	if !st.isDir() {
		return "", nil
	}
	return dir, nil
}

// claudeAccountDir maps a Claude account's folder on the server onto the
// machine: one under the server's home is the same path under the machine's
// home; any other is taken as it is.
func (h *host) claudeAccountDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" || !h.remote() {
		return dir
	}
	if home, err := os.UserHomeDir(); err == nil && within(dir, home) {
		if rhome, err := h.homeDir(); err == nil {
			rel, _ := filepath.Rel(home, dir)
			return filepath.Join(rhome, rel)
		}
	}
	return filepath.Clean(dir)
}

// platformAPIEnv names the API, the run's credential and the task's own scope.
func platformAPIEnv(baseURL, runToken string, task model.Task) map[string]string {
	env := map[string]string{
		envPlatformURL:  baseURL,
		envPlatformTask: task.ID,
	}
	if project := strings.TrimSpace(task.ProjectID); project != "" {
		env[envPlatformProject] = project
	}
	if runToken != "" {
		env[envPlatformToken] = runToken
	}
	return env
}

// claudeConfigDirEnv is the CLAUDE_CONFIG_DIR a run on a Claude account is
// started with: a Claude run, or an OpenCode run on Claude Agent, whose
// Claude Code inherits it (runsOnClaudeAccount). Empty means leave it unset.
// Other runs never get one.
//
// An added account exports its own directory. The default account (~/.claude)
// exports nothing: with CLAUDE_CONFIG_DIR set, Claude Code reads its global
// config from $CLAUDE_CONFIG_DIR/.claude.json instead of ~/.claude.json, so
// exporting ~/.claude would hide the user's MCP servers, folder trust and
// project history from default-account runs. Credentials, settings and
// transcripts resolve to ~/.claude either way, so transcript lookup, limits
// and skill scanning are unaffected.
//
// The one exception is a server that itself runs with CLAUDE_CONFIG_DIR
// naming ~/.claude: that user keeps their global config inside ~/.claude, so
// the value is passed through. A server value naming another directory is
// not: it is usually inherited from the Claude session that started the
// server, and exporting it would move default-account runs onto that account
// while Delta Agent looks for their logs under ~/.claude. Not exporting is not
// enough, because the pane inherits it anyway: the start unsets it in the
// pane's shell (clearShellOverride) and the built-in host strips it.
func claudeConfigDirEnv(task model.Task, run model.Run) string {
	if !runsOnClaudeAccount(run.AgentKind, task.AgentModel) {
		return ""
	}
	dir := strings.TrimSpace(task.AgentConfigDir)
	def := defaultClaudeConfigDir()
	if dir != "" && (def == "" || filepath.Clean(dir) != filepath.Clean(def)) {
		return dir
	}
	// The default account, or an older row that predates the account column.
	if own := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); own != "" && def != "" &&
		filepath.Clean(config.Expand(own)) == filepath.Clean(def) {
		return def
	}
	return ""
}

// workspaceCwd is the directory the agent runs in: the isolated worktree when
// the run has one, otherwise the repository checkout.
func workspaceCwd(task model.Task, run model.Run) string {
	if run.WorktreePath != "" {
		return run.WorktreePath
	}
	return task.RepoPath
}

// prepareWorktree creates the isolated checkout for a run when worktrees are
// enabled for the task, and records its path/branch/base on the run. A run that
// reused a previous worktree skips creation, but only once the checkout is
// proven to be a directory. A dirty main checkout is allowed but reported as a
// visible warning.
func (o *Orchestrator) prepareWorktree(ctx context.Context, task *model.Task, run *model.Run, att *startAttempt) error {
	if run.WorktreePath != "" {
		// newStartRun keeps a previous checkout it could not inspect, so a
		// resumed agent never falls back to the base checkout. Nothing
		// downstream rejects that cwd: herdr's PTY layer may start the shell
		// in the home directory instead. Prove the checkout is usable here,
		// before any workspace exists, and fail the start otherwise.
		exists, err := o.pathExistsFor(ctx, task.RunnerID, run.WorktreePath)
		if err != nil {
			return fmt.Errorf("reuse previous checkout: %w", err)
		}
		if !exists {
			return fmt.Errorf("reuse previous checkout: %s is no longer a directory", run.WorktreePath)
		}
		return nil
	}
	if task.BakeOffID != "" && o.wt == nil && task.RunnerID == "" {
		// Two contenders must never write to the same checkout.
		return errors.New("a bake-off contender runs only in its own worktree, and this server has no worktree root")
	}
	if hasStartTarget(*task) {
		return o.prepareStartTarget(ctx, task, run, att)
	}
	if !o.taskWantsWorktree(*task) {
		return nil
	}
	if task.RunnerID != "" {
		return o.prepareRunnerTaskWorktree(ctx, task, run, att)
	}
	if o.startCheck(task.ID, att) != startIntentNone || ctx.Err() != nil {
		return errStartCancelled
	}
	// A disconnected browser or shutdown must not kill git after it has made
	// the directory but before it finishes registering the checkout. Give the
	// whole inspection/create sequence its own budget, then honour cancellation
	// before persisting or starting an agent.
	createCtx, createCancel := context.WithTimeout(context.WithoutCancel(ctx), worktreeCreateTimeout)
	defer createCancel()
	dirty, derr := o.wt.Dirty(createCtx, task.RepoPath)
	if derr != nil {
		o.log.Debug("worktree: check main checkout", "task", task.ID, "err", derr)
	}
	if o.startCheck(task.ID, att) != startIntentNone || ctx.Err() != nil {
		return errStartCancelled
	}
	if err := o.takeParentCommits(createCtx, *task); err != nil {
		return err
	}
	base, err := o.subtaskBase(createCtx, *task)
	if err != nil {
		return err
	}
	wt, err := o.wt.AdoptOrCreateFrom(createCtx, task.RepoPath, task.ID, task.Title, base)
	if err != nil {
		if o.startCheck(task.ID, att) != startIntentNone || ctx.Err() != nil {
			// Cancellation still wins the task state, but a joined cleanup
			// failure must remain visible: it can leave a path that blocks retry.
			o.log.Warn("worktree: creation failed during cancellation", "task", task.ID, "run", run.ID, "err", err)
			eventCtx, eventCancel := context.WithTimeout(context.WithoutCancel(ctx), worktreePersistTimeout)
			o.timeline(eventCtx, task.ID, run.ID, "worktree.create_failed", map[string]any{
				"error": err.Error(), "cancelled": true,
			})
			eventCancel()
			return errStartCancelled
		}
		return err
	}
	if o.startCheck(task.ID, att) != startIntentNone || ctx.Err() != nil {
		// No agent has touched this checkout yet. A cancellation that won
		// before the path was persisted leaves no run row for later cleanup to
		// find, so remove the unrecorded checkout here. Remove keeps the branch.
		o.removeUnrecordedWorktree(ctx, task.ID, run.ID, task.RepoPath, wt.Path)
		return errStartCancelled
	}
	worktreeRun := *run
	worktreeRun.WorktreePath = wt.Path
	worktreeRun.Branch = wt.Branch
	worktreeRun.BaseCommit = wt.BaseCommit
	worktreeRun.BaseBranch = wt.BaseBranch
	// Persist with a detached, bounded context. A caller cancellation between
	// Create and this write must not leave a completed checkout unrecorded. If
	// this write fails for any reason, the path was never recorded: remove the
	// unrecorded checkout and leave run unchanged so failStart cannot record it
	// through a later full-row update.
	persistCtx, persistCancel := context.WithTimeout(context.WithoutCancel(ctx), worktreePersistTimeout)
	defer persistCancel()
	if err := o.startSetWorktree(persistCtx, task.ID, att, worktreeRun); err != nil {
		o.removeUnrecordedWorktree(ctx, task.ID, run.ID, task.RepoPath, wt.Path)
		return err
	}
	*run = worktreeRun
	afterWorktreePersist()
	if o.startCheck(task.ID, att) != startIntentNone || ctx.Err() != nil {
		// The path is durable, so a later retry can reuse it. Do not create a
		// workspace after cancellation won the create-to-persist race.
		return errStartCancelled
	}
	if dirty {
		o.log.Warn("worktree: main checkout is dirty", "task", task.ID, "repo", task.RepoPath)
		o.timeline(ctx, task.ID, run.ID, "worktree.dirty", map[string]any{
			"repo": task.RepoPath, "branch": wt.Branch, "base_commit": wt.BaseCommit,
		})
		o.appendRunStatus(ctx, task.ID, run.ID, msgWorktreeDirty, i18n.Args{"branch": wt.Branch, "base": wt.BaseBranch})
	}
	return nil
}

// removeUnrecordedWorktree cleans up a checkout created before its run row
// learned its path. Removal is non-forced and succeeds only for a clean checkout;
// the branch is kept so a retry can reattach to it.
func (o *Orchestrator) removeUnrecordedWorktree(ctx context.Context, taskID, runID, repo, path string) {
	cleanupCtx, cleanupCancel := context.WithTimeout(context.WithoutCancel(ctx), worktreePersistTimeout)
	defer cleanupCancel()
	if err := o.wt.Remove(cleanupCtx, repo, path); err != nil {
		o.log.Warn("worktree: remove unrecorded checkout", "task", taskID, "run", runID, "path", path, "err", err)
		// The cleanup budget may be exhausted (for example by a git timeout), so
		// record the blocking path under a fresh cancellation-independent budget.
		eventCtx, eventCancel := context.WithTimeout(context.WithoutCancel(ctx), worktreePersistTimeout)
		defer eventCancel()
		o.timeline(eventCtx, taskID, runID, "worktree.cleanup_failed", map[string]any{
			"path": path, "error": err.Error(),
		})
	}
}

// snapshotCheckout records the shared checkout as a git tree on the run when
// the run has no worktree and the task has no snapshot yet. It runs before the
// workspace exists, so the agent cannot have written anything. Failures are
// logged and leave the task without a diff; a directory outside git is normal.
// The store write goes through the start attempt, so a stop that won the race
// is never overwritten.
func (o *Orchestrator) snapshotCheckout(ctx context.Context, task model.Task, run *model.Run, att *startAttempt) {
	if run.WorktreePath != "" || run.BaseTree != "" {
		return
	}
	if o.startCheck(task.ID, att) != startIntentNone {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, snapshotTimeout)
	tree, err := o.snapshotFor(sctx, task)
	cancel()
	if err != nil {
		switch {
		case errors.Is(err, worktree.ErrNotRepository):
			o.log.Debug("snapshot: not a git checkout", "task", task.ID, "repo", task.RepoPath)
		case ctx.Err() != nil:
			// The start was cancelled; the caller settles it.
		default:
			o.log.Warn("snapshot: checkout not recorded; the task has no diff",
				"task", task.ID, "repo", task.RepoPath, "err", err)
		}
		return
	}
	if err := o.startSetBaseTree(ctx, task.ID, att, run.ID, tree); err != nil {
		if !errors.Is(err, errStartCancelled) {
			o.log.Warn("snapshot: save", "task", task.ID, "run", run.ID, "err", err)
		}
		return
	}
	run.BaseTree = tree
}

// failRunAttempt ends one start attempt without failing its task, so a failed
// resume can fall back to a fresh attempt in the same start call. It refuses to
// write after a user stop/done.
func (o *Orchestrator) failRunAttempt(ctx context.Context, taskID string, att *startAttempt, run model.Run, reason string) error {
	now := time.Now().UTC()
	run.Status = model.RunEnded
	run.EndedAt = &now
	run.ExitReason = reason
	run.LastActivityAt = now
	if err := o.startUpdateRun(ctx, taskID, att, run); err != nil {
		return err
	}
	o.timeline(ctx, taskID, run.ID, "run.failed", map[string]any{
		"reason": reason, "fallback": true,
	})
	o.publish(events.RunUpdated, taskID, run.ID, 0)
	return nil
}

var (
	msgStartExited = i18n.Define("server.status.startExited",
		"The agent exited while it was starting. Its terminal showed:\n{screen}",
		"Status line in a task's conversation. {screen} is the last lines of the agent's terminal, kept as they were.")
	msgResumeExited = i18n.Define("server.status.resumeExited",
		"The agent could not resume its session and exited; starting a fresh session instead. Its terminal showed:\n{screen}",
		"Status line in a task's conversation. {screen} is the last lines of the agent's terminal, kept as they were.")
	msgResumed = i18n.Define("server.status.resumed",
		"Resumed the previous agent session {session}.",
		"Status line in a task's conversation. {session} is the agent CLI's session id.")
	msgResumedNoSession = i18n.Define("server.status.resumedNoSession",
		"Resumed the previous agent session.",
		"Status line in a task's conversation.")
	msgWorktreeDirty = i18n.Define("server.status.worktreeDirty",
		"The repository had uncommitted changes; the task runs in an isolated worktree ({branch}) branched from {base}.",
		"Status line in a task's conversation. {branch} and {base} are git branch names.")
	msgTranscriptMissingDirect = i18n.Define("server.status.transcriptMissingDirect",
		"Delta Agent has not found {agent}'s conversation log for this run, so nothing is shown here yet. "+
			"It keeps looking. To watch the agent now, open the terminal drawer, or run `delta-agent attach {task}`.",
		"Status line in a task's conversation. {agent} is an agent CLI's name (Claude Code, Codex, OpenCode, Antigravity CLI); the text in backticks is a command.")
	msgTranscriptMissing = i18n.Define("server.status.transcriptMissing",
		"Delta Agent has not found {agent}'s conversation log for this run, so nothing is shown here yet. "+
			"It keeps looking. To watch the agent now, open the terminal drawer, or run `herdr session attach {session}` "+
			"and open workspace {workspace}.",
		"Status line in a task's conversation. {agent} is an agent CLI's name (Claude Code, Codex, OpenCode, Antigravity CLI); the text in backticks is a command; {workspace} is a herdr workspace's name.")
)

// msgPermissions is the conversation line for a run that starts in a mode
// Delta Agent enforces. Each branch is the mode's label and summary
// (permissionLabels), which TestPermissionStartStatus keeps in step.
var msgPermissions = i18n.Define("server.status.permissions",
	"Permissions: {mode, select, "+
		"read_only {Read only. Reads and runs read-only commands; never edits and never stops to ask.} "+
		"ask {Ask first. Asks before editing files or running commands.} "+
		"edit {Auto-edit. Edits files in the workspace without asking; asks before running commands.} "+
		"sandbox {Sandboxed. Edits the workspace and runs commands in a sandbox with no network, without asking; anything else is refused, never asked.} "+
		"full {Full auto. Never asks and runs everything, without a sandbox.} "+
		"other {{label}. {summary}}}",
	"Status line in a task's conversation when a run starts: the permission mode's label and what it lets the agent do. "+
		"Each branch is a mode; keep the labels as the permission-mode field words them.")

// permissionStartStatus is the conversation line for a run that starts in a
// mode Delta Agent enforces, so the human sees what the agent may do unasked.
func permissionStartStatus(mode string) statusLine {
	return sayStatus(msgPermissions, i18n.Args{
		"mode": mode, "label": permissionLabel(mode), "summary": permissionLabels[mode][1],
	})
}

// startExitedStatus is the visible line written when the agent exited before
// it was ready, with the last lines its terminal showed.
func startExitedStatus(resumed bool, screen string) statusLine {
	if resumed {
		return sayStatus(msgResumeExited, i18n.Args{"screen": screen})
	}
	return sayStatus(msgStartExited, i18n.Args{"screen": screen})
}

// resumeStatusMessage is the visible marker written when an attempt reattaches
// to the previous agent session.
func resumeStatusMessage(sessionID string) statusLine {
	if sessionID == "" {
		return sayStatus(msgResumedNoSession, nil)
	}
	return sayStatus(msgResumed, i18n.Args{"session": sessionID})
}

// startCheck reports the user intent that ended the attempt, if any. Callers
// must not hold o.mu.
func (o *Orchestrator) startCheck(taskID string, att *startAttempt) startIntent {
	o.mu.Lock()
	defer o.mu.Unlock()
	if cur, ok := o.starting[taskID]; ok && cur == att {
		return att.intent
	}
	return startIntentNone
}

// startingFor reports whether a start attempt is in flight for a task. While it
// is, the attempt owns initial-prompt delivery so an idle event cannot race it.
func (o *Orchestrator) startingFor(taskID string) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	_, ok := o.starting[taskID]
	return ok
}

// startIntentFor reports the terminal intent of the current start attempt, or
// startIntentNone when no attempt is in flight. Callers must not hold o.mu.
func (o *Orchestrator) startIntentFor(taskID string) startIntent {
	o.mu.Lock()
	defer o.mu.Unlock()
	if att, ok := o.starting[taskID]; ok {
		return att.intent
	}
	return startIntentNone
}

// startWriteAllowedLocked reports whether the attempt is still allowed to
// mutate durable start state. The attempt and its intent share o.mu, so a
// status write can never land after a user stop/done.
func (o *Orchestrator) startWriteAllowedLocked(taskID string, att *startAttempt) bool {
	cur, ok := o.starting[taskID]
	return ok && cur == att && att.intent == startIntentNone
}

func (o *Orchestrator) startCreateRun(ctx context.Context, task model.Task, att *startAttempt, run *model.Run) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.startWriteAllowedLocked(task.ID, att) {
		return errStartCancelled
	}
	// The run records how its account is billed now, so a later change of
	// the account's mode leaves this attempt's spend where it was counted.
	billing, err := o.taskBilling(ctx, task)
	if err != nil {
		return err
	}
	run.Billing = billing
	// Inserting the run and flipping the task to starting is one transaction,
	// so a cancelled context or a failed write can never leave a non-ended run
	// row behind for a task that is not starting.
	if err := o.checkProjectCost(ctx, task, billing); err != nil {
		return err
	}
	if err := o.st.CreateRunStarting(ctx, *run); err != nil {
		return err
	}
	att.counted = true
	if att.switching {
		o.switching[task.ID] = run.ID
	}
	return nil
}

func (o *Orchestrator) startUpdateRun(ctx context.Context, taskID string, att *startAttempt, run model.Run) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.startWriteAllowedLocked(taskID, att) {
		return errStartCancelled
	}
	if err := o.st.UpdateRun(ctx, run); err != nil {
		return err
	}
	// Ending the row mid-attempt (a failed resume before its fresh fallback)
	// takes it out of the store's slot count, so the attempt counts in memory
	// again until startCreateRun inserts the replacement.
	att.counted = run.Status != model.RunEnded
	return nil
}

// startSetWorktree records the run's worktree through the narrow store writer,
// so a late full-row update cannot roll the fields back.
func (o *Orchestrator) startSetWorktree(ctx context.Context, taskID string, att *startAttempt, run model.Run) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.startWriteAllowedLocked(taskID, att) {
		return errStartCancelled
	}
	return o.st.SetRunWorktree(ctx, run.ID, model.WorktreeRef{
		Path:       run.WorktreePath,
		Branch:     run.Branch,
		BaseCommit: run.BaseCommit,
		BaseBranch: run.BaseBranch,
	})
}

// startSetBaseTree records the run's checkout snapshot through the narrow
// store writer, refused once a stop or done won the attempt.
func (o *Orchestrator) startSetBaseTree(ctx context.Context, taskID string, att *startAttempt, runID, tree string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.startWriteAllowedLocked(taskID, att) {
		return errStartCancelled
	}
	return o.st.SetRunBaseTree(ctx, runID, tree)
}

// startSetModel records the exact model a family was resolved to, refused
// once a stop or done won the attempt.
func (o *Orchestrator) startSetModel(ctx context.Context, taskID string, att *startAttempt, runID, mdl string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.startWriteAllowedLocked(taskID, att) {
		return errStartCancelled
	}
	return o.st.SetRunAgentModel(ctx, runID, mdl)
}

// startSetSandbox records the recipe a run starts with, refused once a stop or
// done won the attempt.
func (o *Orchestrator) startSetSandbox(ctx context.Context, taskID string, att *startAttempt, runID string, recipe *model.SandboxRecipe) error {
	return o.startWrite(taskID, att, func() error { return o.st.SetRunSandbox(ctx, runID, recipe) })
}

// startWrite makes one write of a start, refused once a stop or done won the
// attempt.
func (o *Orchestrator) startWrite(taskID string, att *startAttempt, write func() error) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.startWriteAllowedLocked(taskID, att) {
		return errStartCancelled
	}
	return write()
}

// cancelStart cleans up a start attempt that lost to a user stop/done and
// returns the current task. Any workspace the attempt already created is
// closed, and a task left in starting is settled to stopped so the dashboard
// does not show a phantom start (MarkDone deliberately refuses starting).
func (o *Orchestrator) cancelStart(ctx context.Context, taskID, workspaceID string) (*model.TaskView, error) {
	o.settleCancelledStart(ctx, taskID, workspaceID)
	return o.GetTask(ctx, taskID)
}

func (o *Orchestrator) settleCancelledStart(ctx context.Context, taskID, workspaceID string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	o.closeWorkspaceBackground(workspaceID)

	var runID string
	o.mu.Lock()
	if task, err := o.st.GetTask(ctx, taskID); err == nil && task != nil && task.Status == model.TaskStarting {
		if id, err := o.finishTaskLocked(ctx, task, model.TaskStopped, "start cancelled"); err == nil {
			runID = id
		}
	}
	o.mu.Unlock()
	if runID != "" {
		o.timeline(ctx, taskID, runID, "task.stopped", map[string]any{"reason": "start cancelled"})
		o.publish(events.TaskUpdated, taskID, runID, 0)
	}
}

// failStart records an infrastructure failure for an unfinished start unless a
// user stop/done won the race. It closes any workspace the attempt created and
// returns the persisted failure to the caller instead of a 200 with a failed
// task body.
func (o *Orchestrator) failStart(ctx context.Context, task *model.Task, run model.Run, att *startAttempt, reason string, cause error) (*model.TaskView, error) {
	o.closeWorkspaceBackground(run.WorkspaceID)
	if !o.abortStart(ctx, task, run, att, reason) {
		o.settleCancelledStart(ctx, task.ID, "")
		return o.GetTask(ctx, task.ID)
	}
	return nil, asUnavailable(cause)
}

// abortStart records a failed attempt when the run never reached a prompt. It
// refuses to overwrite a user stop/done and reports whether the failure was
// persisted.
func (o *Orchestrator) abortStart(ctx context.Context, task *model.Task, run model.Run, att *startAttempt, reason string) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	now := time.Now().UTC()

	o.mu.Lock()
	if cur, ok := o.starting[task.ID]; ok && cur == att && att.intent != startIntentNone {
		o.mu.Unlock()
		return false
	}
	run.Status = model.RunEnded
	run.EndedAt = &now
	run.ExitReason = reason
	run.LastActivityAt = now
	if err := o.st.UpdateRun(ctx, run); err != nil {
		o.log.Warn("abort start: update run", "run", run.ID, "err", err)
	}
	if err := o.st.SetTaskStatus(ctx, task.ID, model.TaskFailed, reason); err != nil {
		o.log.Warn("abort start: set status", "task", task.ID, "err", err)
	} else {
		task.Status = model.TaskFailed
		task.Error = reason
		task.UpdatedAt = now
		task.FinishedAt = &now
	}
	o.mu.Unlock()

	o.timeline(ctx, task.ID, run.ID, "run.failed", map[string]any{"reason": reason})
	o.publish(events.TaskUpdated, task.ID, run.ID, 0)
	o.kickQueue()
	o.notifyTask(task.ID, run.ID, task.Title, model.TaskFailed, reason)
	o.notifyWebhook(task.ID, run.ID, task.Title, model.TaskFailed, reason)
	o.reportSubtaskStatus(task.ID, run.ID, model.TaskFailed, reason)
	return true
}

// attachStart registers the run only while its attempt is still current and no
// user stop/done has arrived.
func (o *Orchestrator) attachStart(ctx context.Context, task model.Task, run model.Run, paneID string, att *startAttempt) bool {
	return o.attachGuarded(ctx, task, run, paneID, func() bool {
		cur, ok := o.starting[task.ID]
		return ok && cur == att && att.intent == startIntentNone
	})
}

// abortAttachedStart closes a run that was registered but then cancelled by a
// user intent before the first prompt could be submitted.
func (o *Orchestrator) abortAttachedStart(ctx context.Context, taskID, runID string) {
	o.mu.Lock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != runID {
		o.mu.Unlock()
		return
	}
	workspaceID := ar.run.WorkspaceID
	o.mu.Unlock()

	o.closeWorkspace(ctx, workspaceID)
	if err := o.transition(taskID, model.TaskStopped, model.RunEnded, "start cancelled"); err != nil {
		return
	}
	o.timeline(ctx, taskID, runID, "run.stopped", map[string]any{"reason": "start cancelled"})
}

func (o *Orchestrator) closeWorkspace(ctx context.Context, workspaceID string) {
	if workspaceID == "" || o.client() == nil {
		return
	}
	// First, or a session would take the end of its pane for a crash.
	o.dropBridgeSessions(func(s *bridgeSession) bool { return s.workspaceID == workspaceID })
	if err := o.client().WorkspaceClose(ctx, workspaceID); err != nil {
		o.log.Warn("close workspace", "workspace", workspaceID, "err", err)
	}
}

// closeWorkspaceBackground cleans up after a cancelled attempt whose context
// may already be canceled.
func (o *Orchestrator) closeWorkspaceBackground(workspaceID string) {
	if workspaceID == "" || o.client() == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	o.closeWorkspace(ctx, workspaceID)
}

// StopTask closes the agent workspace and moves the task to stopped. It works
// from every state, including starting, failed and done; stopped is idempotent.
func (o *Orchestrator) StopTask(ctx context.Context, taskID string) (*model.TaskView, error) {
	return o.StopTaskAs(ctx, Human, taskID)
}

// StopTaskAs is StopTask on behalf of c: an agent stops only the tasks its
// own task created, never its own.
func (o *Orchestrator) StopTaskAs(ctx context.Context, c Caller, taskID string) (*model.TaskView, error) {
	if err := o.authorizeTaskAction(ctx, c, taskID, taskActionStop); err != nil {
		return nil, err
	}
	o.mu.Lock()
	// Stop kills the task's checks too, even when the task is already
	// stopped and only a manual run of them is in flight.
	o.cancelChecks(taskID, errChecksStopped)
	ar, active := o.active[taskID]
	if att, ok := o.starting[taskID]; ok {
		att.intent = startIntentStop
		att.cancel()
	}
	o.mu.Unlock()

	if active {
		o.closeWorkspace(ctx, ar.run.WorkspaceID)
		if err := o.transition(taskID, model.TaskStopped, model.RunEnded, "stopped"); err != nil {
			if !errors.Is(err, ErrConflict) {
				return nil, err
			}
			// The run ended concurrently; persist stopped from the durable
			// state instead of reporting a conflict.
		} else {
			o.timeline(ctx, taskID, ar.run.ID, "run.stopped", nil)
			o.removeRunContainerOf(ar.run)
			return o.GetTask(ctx, taskID)
		}
	}
	return o.stopInactive(ctx, taskID)
}

// stopInactive moves a task with no live run to stopped through the state
// machine. The latest run, if still open, is closed with it.
func (o *Orchestrator) stopInactive(ctx context.Context, taskID string) (*model.TaskView, error) {
	o.mu.Lock()
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		o.mu.Unlock()
		return nil, err
	}
	if task == nil {
		o.mu.Unlock()
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	if task.Status == model.TaskStopped || !canStop(task.Status) {
		o.mu.Unlock()
		return o.GetTask(ctx, taskID)
	}
	runID, err := o.finishTaskLocked(ctx, task, model.TaskStopped, "stopped")
	o.mu.Unlock()
	if err != nil {
		return nil, err
	}
	o.timeline(ctx, taskID, runID, "task.stopped", map[string]any{})
	o.publish(events.TaskUpdated, taskID, runID, 0)
	o.reportSubtaskStatus(taskID, runID, model.TaskStopped, "stopped")
	return o.GetTask(ctx, taskID)
}

// RetryTask starts a new attempt for a task that is no longer active. When the
// latest attempt recorded an agent session id that got a turn and the kind can
// resume, the new attempt reattaches to that session instead of starting a
// fresh one; a failed reattach (refused, or the agent exited before it was
// ready) falls back once to a normal start. Manual Start always starts fresh.
func (o *Orchestrator) RetryTask(ctx context.Context, taskID string) (*model.TaskView, error) {
	return o.RetryTaskAs(ctx, Human, taskID)
}

// RetryTaskAs is RetryTask on behalf of c: an agent retries only the tasks
// its own task created, never its own.
func (o *Orchestrator) RetryTaskAs(ctx context.Context, c Caller, taskID string) (*model.TaskView, error) {
	return o.retryTask(ctx, c, taskID, nil)
}

// beginRetryAs is RetryTaskAs that returns once the new run is recorded, or
// when it was refused before that. The start goes on by itself, detached from
// ctx, and a failure from there on is on the task.
func (o *Orchestrator) beginRetryAs(ctx context.Context, c Caller, taskID string) error {
	return o.beginStart(ctx, func(ctx context.Context, began func()) error {
		_, err := o.retryTask(ctx, c, taskID, began)
		return err
	})
}

// beginStartAs is StartTask for a queued task that returns as beginRetryAs
// does. Its caller has checked who asks.
func (o *Orchestrator) beginStartAs(ctx context.Context, taskID string) error {
	return o.beginStart(ctx, func(ctx context.Context, began func()) error {
		_, err := o.startTask(ctx, taskID, startOptions{began: began})
		return err
	})
}

func (o *Orchestrator) beginStart(ctx context.Context, start func(ctx context.Context, began func()) error) error {
	// As in startTask: no start slips in after the shutdown stopped them.
	o.mu.Lock()
	if o.closed || o.startsStopped {
		o.mu.Unlock()
		return conflict("orchestrator is shutting down")
	}
	o.startingWG.Add(1)
	o.mu.Unlock()
	began, ended := make(chan struct{}), make(chan error, 1)
	go func() {
		defer o.startingWG.Done()
		ended <- start(context.WithoutCancel(ctx), sync.OnceFunc(func() { close(began) }))
	}()
	select {
	case <-began:
		return nil
	case err := <-ended:
		select {
		case <-began:
			return nil
		default:
			return err
		}
	}
}

// retryTask is RetryTaskAs; began is startOptions.began.
func (o *Orchestrator) retryTask(ctx context.Context, c Caller, taskID string, began func()) (*model.TaskView, error) {
	if err := o.authorizeTaskAction(ctx, c, taskID, taskActionRetry); err != nil {
		return nil, err
	}
	if !c.Agent {
		// A person starting the task again gives it one more task limit;
		// an agent retrying its subtask does not.
		o.resetTaskSpend(ctx, taskID)
	}
	if err := o.questionRetried(ctx, c, taskID); err != nil {
		return nil, err
	}
	return o.startTask(ctx, taskID, startOptions{Resume: true, began: began})
}

// MarkDone records the human judgement that the work is complete. It routes
// through the state machine: queued, running/needs_input/review and stopped are
// allowed; failed and in-flight starting are refused.
func (o *Orchestrator) MarkDone(ctx context.Context, taskID string) (*model.TaskView, error) {
	return o.MarkDoneWithOptions(ctx, taskID, MarkDoneOptions{})
}

// MarkDoneOptions lets a caller override an incomplete rubric. The override is
// explicit, never implicit: the API only sets it after the human confirms.
type MarkDoneOptions struct {
	Force bool `json:"force"`

	// Set by Delta Agent's own completions, never decoded. expect refuses the
	// completion unless the task is in that status at the moment it is
	// applied, so a reply that sent the task back to work wins. only refuses
	// it in any other turn than that one, and unless that turn has settled: a
	// reply can be answered and in review again. event adds members to the
	// task.done timeline event.
	expect model.TaskStatus
	only   *turnRef
	event  map[string]any
}

// MarkDoneWithOptions is MarkDone with an explicit rubric override. The rubric
// gate runs before any state change, so a refused completion leaves the task
// and its agent untouched.
//
// Marking a task done that ran sub-issues in subtasks covers those subtasks
// too (completeSubIssueTasks).
func (o *Orchestrator) MarkDoneWithOptions(ctx context.Context, taskID string, opts MarkDoneOptions) (*model.TaskView, error) {
	view, err := o.markTaskDone(ctx, taskID, opts)
	if err != nil {
		return nil, err
	}
	if opts.expect != "" {
		// Delta Agent's own completion is nobody's verdict on the subtasks.
		return view, nil
	}
	if o.completeSubIssueTasks(ctx, view.Task) {
		return o.GetTask(ctx, taskID)
	}
	return view, nil
}

func (o *Orchestrator) markTaskDone(ctx context.Context, taskID string, opts MarkDoneOptions) (*model.TaskView, error) {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	if !opts.Force {
		if err := o.rubricGate(ctx, *task); err != nil {
			return nil, err
		}
	}
	if opts.expect != "" {
		// Delta Agent closes no task whose commits wait for a person.
		if err := o.settledCommits(ctx, *task); err != nil {
			return nil, err
		}
	}
	doneEvent := map[string]any{}
	if opts.Force && len(task.Rubric) > 0 {
		doneEvent["rubric_forced"] = true
	}
	// The UI asks before completing over a failing or running check; the
	// event records what the checks showed at that moment. Done itself is
	// not gated on checks.
	if checks := o.checksForDone(ctx, taskID); len(checks) > 0 {
		doneEvent["checks"] = checks
	}
	for key, value := range opts.event {
		doneEvent[key] = value
	}

	o.mu.Lock()
	ar, active := o.active[taskID]
	att, starting := o.starting[taskID]
	if active {
		status := ar.task.Status
		if opts.expect != "" && (starting || status != opts.expect) {
			o.mu.Unlock()
			return nil, conflict("task %s is %s, not %s", taskID, status, opts.expect)
		}
		if opts.only != nil {
			if _, settled := o.settledRunLocked(taskID); !settled || *opts.only != (turnRef{ar.run.ID, ar.turnID}) {
				o.mu.Unlock()
				return nil, conflict("task %s has moved on", taskID)
			}
		}
		if !canMarkDone(status) {
			if starting {
				// Cancel the staging goroutine so it does not leave an agent or
				// workspace behind; the transition itself stays refused.
				att.intent = startIntentDone
				att.cancel()
			}
			o.mu.Unlock()
			return nil, conflict("task %s is %s; stop it before marking done", taskID, status)
		}
		runID := ar.run.ID
		workspaceID := ar.run.WorkspaceID
		if len(ar.background) > 0 {
			// Closing the workspace ends the agent and the work it left
			// running; record what that was.
			doneEvent["background_stopped"] = backgroundSummary(ar.background)
		}
		o.mu.Unlock()
		o.closeWorkspace(ctx, workspaceID)
		if err := o.transition(taskID, model.TaskDone, model.RunEnded, "done"); err != nil {
			return nil, err
		}
		o.clearUsageLimited(ctx, taskID, "done")
		o.timeline(ctx, taskID, runID, "task.done", doneEvent)
		o.releaseTaskGit(ctx, taskID, task.RunnerID, false)
		o.cleanupDoneScratchpads(ctx, taskID)
		return o.GetTask(ctx, taskID)
	}

	task, err = o.st.GetTask(ctx, taskID)
	if err != nil {
		o.mu.Unlock()
		return nil, err
	}
	if task == nil {
		o.mu.Unlock()
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	if opts.only != nil || opts.expect != "" && (starting || task.Status != opts.expect) {
		o.mu.Unlock()
		return nil, conflict("task %s is %s, not %s", taskID, task.Status, opts.expect)
	}
	if starting {
		switch task.Status {
		case model.TaskQueued:
			// The autostart/manual attempt has not committed to starting yet.
			// Cancelling it and persisting done is a legal queued -> done move.
			att.intent = startIntentDone
			att.cancel()
		case model.TaskStarting:
			att.intent = startIntentDone
			att.cancel()
			o.mu.Unlock()
			return nil, conflict("task %s is starting; stop it before marking done", taskID)
		}
	}
	if !canMarkDone(task.Status) {
		o.mu.Unlock()
		return nil, conflict("task %s is %s and cannot be marked done", taskID, task.Status)
	}
	if task.Status == model.TaskDone {
		o.mu.Unlock()
		o.clearUsageLimited(ctx, taskID, "done")
		o.cleanupDoneScratchpads(ctx, taskID)
		return o.GetTask(ctx, taskID)
	}
	runID, err := o.finishTaskLocked(ctx, task, model.TaskDone, "done")
	o.mu.Unlock()
	if err != nil {
		return nil, err
	}
	o.clearUsageLimited(ctx, taskID, "done")
	o.timeline(ctx, taskID, runID, "task.done", doneEvent)
	o.publish(events.TaskUpdated, taskID, runID, 0)
	o.notifyWebhook(taskID, runID, task.Title, model.TaskDone, "done")
	o.reportSubtaskStatus(taskID, runID, model.TaskDone, "done")
	o.releaseTaskGit(ctx, taskID, task.RunnerID, false)
	o.cleanupDoneScratchpads(ctx, taskID)
	return o.GetTask(ctx, taskID)
}

// finishTaskLocked persists a terminal status for a task with no live in-memory
// run, ending the latest run with it. Callers hold o.mu; it performs no herdr
// I/O. It returns the latest run id (or "").
func (o *Orchestrator) finishTaskLocked(ctx context.Context, task *model.Task, status model.TaskStatus, reason string) (string, error) {
	if !canTransition(task.Status, status) {
		return "", conflict("illegal transition %s -> %s", task.Status, status)
	}
	now := time.Now().UTC()
	runID := ""
	run, err := o.st.LatestRun(ctx, task.ID)
	if err != nil {
		return "", err
	}
	if run != nil {
		runID = run.ID
		if run.Status != model.RunEnded {
			run.Status = model.RunEnded
			run.EndedAt = &now
			run.ExitReason = reason
			run.LastActivityAt = now
			if err := o.st.UpdateRun(ctx, *run); err != nil {
				return "", err
			}
		}
	}
	errMsg := ""
	if status == model.TaskFailed {
		errMsg = reason
	}
	if err := o.st.SetTaskStatus(ctx, task.ID, status, errMsg); err != nil {
		return "", err
	}
	o.cancelChecks(task.ID, checksLeftCause(status))
	task.Status = status
	task.Error = errMsg
	task.UpdatedAt = now
	if status.Terminal() {
		task.FinishedAt = &now
		// A terminal task frees a queue slot; wake the scheduler even when the
		// caller (stop/mark-done) raced an in-flight start.
		o.kickQueue()
	}
	return runID, nil
}

// asUnavailable wraps transport-level herdr failures so the API answers 503
// instead of 500. Protocol errors keep their typed mapping at the API layer.
func asUnavailable(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, herdr.ErrClosed),
		errors.Is(err, io.EOF),
		errors.Is(err, io.ErrUnexpectedEOF),
		errors.Is(err, net.ErrClosed),
		errors.Is(err, context.DeadlineExceeded),
		errors.Is(err, syscall.ECONNREFUSED),
		errors.Is(err, syscall.ECONNRESET),
		errors.Is(err, syscall.EPIPE):
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	return err
}

// deliverPrompt writes a follow-up message to the agent, records it, and arms
// a turn watcher. person marks a person's reply, which starts a new task-limit
// window; a message from an agent or from Delta Agent does not, and is refused
// while the task is paused at its limit.
func (o *Orchestrator) deliverPrompt(ctx context.Context, taskID, text string, person bool) (int64, error) {
	return o.deliverPromptAs(ctx, taskID, text, false, person)
}

// deliverInitialPrompt writes the task's original prompt and records
// run.prompt_delivery_id when the message is appended.
func (o *Orchestrator) deliverInitialPrompt(ctx context.Context, taskID, text string) (int64, error) {
	return o.deliverPromptAs(ctx, taskID, text, true, false)
}

// deliverPromptAs writes a message to the agent, records it, and arms a turn
// watcher. It returns once submission is confirmed by observed activity (or a
// terminal submission error), not when the turn finishes.
//
// initial claims delivery of the run's original prompt: concurrent callers (a
// start attempt and an idle event) get (0, nil) for the loser, so the prompt is
// never appended twice. The delivery marker is written as soon as the user
// message is durable, and the pending prompt is cleared at the same point.
func (o *Orchestrator) deliverPromptAs(ctx context.Context, taskID, text string, initial, person bool) (int64, error) {
	if initial && o.startIntentFor(taskID) != startIntentNone {
		return 0, errStartCancelled
	}
	o.mu.Lock()
	ar, ok := o.active[taskID]
	if !ok {
		o.mu.Unlock()
		return 0, conflict("task %s has no live agent", taskID)
	}
	if initial {
		if att, ok := o.starting[taskID]; ok && att.intent != startIntentNone {
			o.mu.Unlock()
			return 0, errStartCancelled
		}
		if ar.run.PromptDeliveryID != "" || ar.initialDelivering {
			o.mu.Unlock()
			return 0, nil
		}
		ar.initialDelivering = true
	} else if ar.unreported {
		o.mu.Unlock()
		return 0, conflict("the agent is waiting for an answer to its dialog; answer it first")
	}
	target := ar.run.AgentName
	if target == "" {
		target = ar.run.PaneID
	}
	runID, kind, transport := ar.run.ID, ar.run.AgentKind, ar.run.Transport
	o.mu.Unlock()

	if initial {
		defer func() {
			o.mu.Lock()
			if cur, ok := o.active[taskID]; ok && cur.run.ID == runID {
				cur.initialDelivering = false
			}
			o.mu.Unlock()
		}()
	}

	// Refuse to type into an agent that is mid-turn or sitting in an approval
	// dialog: the bytes would be interleaved with UI the agent owns. This check
	// happens before consuming a turn number or clearing the pending dialog, so
	// a refused delivery leaves the run exactly as it was.
	if o.client() != nil {
		if a, err := o.client().AgentGet(ctx, target); err == nil {
			switch o.statusOf(ctx, kind, target, a.AgentStatus) {
			case "blocked":
				return 0, conflict("the agent is waiting for an answer to its dialog; answer it first")
			case "working":
				return 0, conflict("agent is still working; wait for the turn to finish")
			}
		}
		// A question herdr does not report would take the prompt's Enter as
		// its answer. Park on it: the initial prompt is kept for later, and a
		// follow-up is refused as it is while a reported dialog waits (the
		// composer keeps its text). A screen that cannot be read is typed into
		// as before. The question can still come up between this read and
		// herdr typing the text; that window is the same for both.
		if raw, err := o.readVisible(ctx, target); err == nil {
			if d, pending := o.unreportedOn(taskID, runID, raw); d != nil {
				o.parkUnreported(ctx, taskID, runID, d, pending)
				if initial {
					return 0, errUnreportedDialog
				}
				return 0, conflict("the agent is waiting for an answer to its dialog; answer it first")
			}
			if q := o.askingOn(ctx, taskID, runID, raw); q != nil && !initial {
				o.parkAsked(ctx, taskID, runID, target, q)
				return 0, conflict("the agent is waiting for an answer to its dialog; answer it first")
			}
			o.unreportedGone(ctx, taskID, runID)
		}
	}
	if !initial {
		o.offerCommits(ctx, taskID)
	}

	// The run may have been replaced or ended while the status check ran.
	// Revalidate it under o.mu before mutating turn state, then advance the
	// turn counter and clear the parked dialog.
	o.mu.Lock()
	if cur, ok := o.active[taskID]; !ok || cur.run.ID != runID {
		o.mu.Unlock()
		return 0, conflict("task %s has no live agent", taskID)
	}
	resumed := false
	if !initial {
		billing, err := o.runBilling(ctx, ar.task, ar.run)
		if err == nil {
			err = o.checkProjectCost(ctx, ar.task, billing)
		}
		if err != nil {
			o.mu.Unlock()
			return 0, err
		}
		switch {
		case person:
			// An agent's proposal lifts the pause that its card showed, no other.
			if err := o.sameSpendPause(ctx, ar); err != nil {
				o.mu.Unlock()
				return 0, err
			}
			resumed = o.resumeSpendLocked(ctx, ar)
		case ar.spend.paused:
			o.mu.Unlock()
			return 0, errSpendPaused
		}
	}
	ar.turnID++
	turn := ar.turnID
	ar.pending = ""
	ar.dialog = nil
	ar.askedLocked()
	ar.unreported = false
	projectID, asked := ar.task.ProjectID, ar.task
	o.mu.Unlock()
	o.questionTurn(ctx, asked, person)
	// A new turn: a hold at the spend limit, or a question, met again in it
	// is notified again.
	o.forgetDialogNotices(taskID, runID, true)
	if resumed {
		o.timeline(ctx, taskID, runID, eventSpendTaskResumed, nil)
	}

	// The agent gets the text as typed; the stored copy is masked like the
	// agent's replies, so a key pasted into the composer is not kept.
	now := time.Now().UTC()
	msg := model.Message{
		RunID: runID, Role: model.RoleUser, Kind: model.KindText,
		Content: o.maskerFor(ctx, projectID).Mask(text), CreatedAt: now, SourceKey: fmt.Sprintf("user:%d", turn),
		// The words of an agent of Agent mode are not the person's it acts for.
		ActorName: actingAgent(ctx),
	}
	var seq int64
	var err error
	if initial {
		// Claim and append under o.mu: Stop/MarkDone record their intent under
		// the same lock, so a winning intent can never be followed by the
		// original prompt reaching the agent.
		o.mu.Lock()
		current, ok := o.active[taskID]
		if !ok || current.run.ID != runID {
			o.mu.Unlock()
			return 0, conflict("task %s has no live agent", taskID)
		}
		if att, ok := o.starting[taskID]; ok && att.intent != startIntentNone {
			o.mu.Unlock()
			return 0, errStartCancelled
		}
		seq, err = o.st.AppendMessage(ctx, msg)
		if err == nil {
			current.initialPrompt = ""
			if current.run.Transport == "" {
				// Nothing was typed that a dialog could swallow.
				current.initialTyped = text
			}
			current.run.PromptDeliveryID = initialDeliveryMarker(seq)
		}
		o.mu.Unlock()
		if err == nil {
			o.persistInitialMarker(taskID, runID, seq)
		}
	} else {
		seq, err = o.st.AppendMessage(ctx, msg)
	}
	if err != nil {
		return 0, err
	}
	o.publish(events.MessageAppended, taskID, runID, seq)
	_ = o.transition(taskID, model.TaskRunning, model.RunRunning, "")

	errCh := make(chan error, 1)
	o.markDelivering(taskID, runID, turn, text)
	go func() {
		defer o.endDelivering(taskID, runID, turn)
		err := o.routeOf(transport).send(context.Background(), target, text)
		if err == nil && o.promptLeftInInput(taskID, runID, target, text, turn) {
			err = errPromptLeftInInput
		}
		if herdr.IsCode(err, "agent_prompt_stalled") {
			err = o.recoverStalled(taskID, runID, target, text, turn, initial, err)
		}
		// This goroutine owns the verdict, so it records an unsent prompt once,
		// before the confirmation gate below can return.
		if herdr.IsCode(err, "agent_prompt_stalled") || herdr.IsCode(err, "timeout") {
			o.timeline(context.Background(), taskID, runID, "prompt.unconfirmed", map[string]any{"error": err.Error()})
		}
		errCh <- err
		o.finishTurn(taskID, turn, err)
	}()

	// Confirmation gate: a prompt that reached the agent produces working or
	// blocked within a few seconds. Report submission errors immediately.
	deadline := time.Now().Add(activityGrace)
	for time.Now().Before(deadline) {
		select {
		case err := <-errCh:
			if err == nil {
				return seq, nil
			}
			if herdr.IsCode(err, "agent_blocked") {
				_ = o.transition(taskID, model.TaskNeedsInput, model.RunNeedsInput, "")
				return seq, conflict("agent is waiting for approval")
			}
			if herdr.IsCode(err, "agent_prompt_stalled") || herdr.IsCode(err, "timeout") {
				return seq, nil
			}
			return seq, err
		case <-time.After(200 * time.Millisecond):
		}
		if o.client() == nil {
			return seq, nil
		}
		if o.recovering(taskID, runID, turn) {
			// herdr's working/blocked is not proof of the turn here: Claude
			// can show a busy title while its startup hooks finish, with the
			// prompt still unsent. The recovery reports the outcome itself.
			return seq, nil
		}
		a, err := o.client().AgentGet(ctx, target)
		if err == nil && (a.AgentStatus == "working" || a.AgentStatus == "blocked") {
			return seq, nil
		}
	}
	o.timeline(ctx, taskID, runID, "prompt.unconfirmed", map[string]any{"reason": "no activity observed"})
	return seq, nil
}

// persistInitialMarker writes run.prompt_delivery_id after the in-memory marker
// was set under o.mu together with the appended message. A marker write failure
// is logged but not fatal: the user message is already durable, so
// RunHasUserText stops a restart from reseeding the prompt even without it.
func (o *Orchestrator) persistInitialMarker(taskID, runID string, seq int64) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Narrow UPDATE: a concurrent transition may have changed status/session
	// fields, and a full-row write would roll them back.
	if err := o.st.SetRunPromptDeliveryID(ctx, runID, initialDeliveryMarker(seq)); err != nil {
		o.log.Warn("persist initial prompt marker", "task", taskID, "run", runID, "err", err)
	}
}

// recoverStalled sends a prompt whose Enter was lost. herdr typed the text and
// Enter but saw no turn start (agent_prompt_stalled). Two causes are known:
//
//   - The agent was redrawing as the bytes arrived, for example right after
//     Claude's folder-trust dialog. The text sits in the input box and one
//     Enter sends it.
//   - The agent's UI was not running yet. herdr reports a fresh Claude idle as
//     soon as its own SessionStart hook has run, but Claude draws nothing until
//     all of its SessionStart hooks have finished. Everything typed before then
//     is read as one paste when the UI starts: the text shows up in the input
//     box, its Enter turned into a newline, and an Enter pressed while waiting
//     is lost the same way.
//
// Enter is pressed when the agent is idle on a screen that has been still for
// screenSettleQuiet and differs from the screen the previous Enter went to, or
// has been idle for screenSettleMax on a screen that never stops changing.
// The first Enter goes to any such screen, which fixes the redraw case. Only
// an initial prompt can meet a UI that has not started, so only an initial
// prompt is then watched for up to promptRecoveryWindow, with a further Enter
// each time the screen settles showing the prompt: that proves the UI is up
// and holds it. A turn that starts within resubmitGrace of an Enter is awaited
// as usual. herdr's working status on its own proves nothing here, because
// Claude shows a busy title while its startup hooks finish.
//
// The text is never typed again. On an empty input Enter is a no-op in Claude,
// Codex and OpenCode, so a prompt that did go through (a turn faster than
// herdr's sampling) is not sent twice. Slash commands are left alone: they
// legitimately start no turn and can leave a picker open that Enter would
// confirm.
//
// Enter is never pressed while the agent shows a question herdr does not
// report (unreported.go), which a prompt typed before the UI started waits
// behind: the task is parked on it and the recovery waits, with no time limit,
// until it has been answered, then carries on as above.
//
// It returns nil once a recovered turn has settled or the agent opened a
// dialog, the wait error if that wait fails, or stalled when the prompt was not
// seen to go through.
func (o *Orchestrator) recoverStalled(taskID, runID, target, text string, turn int64, initial bool, stalled error) error {
	if strings.HasPrefix(strings.TrimSpace(text), "/") {
		return stalled
	}
	if !o.claimRecovery(taskID, runID, turn) {
		return stalled
	}
	defer o.releaseRecovery(taskID, runID, turn)

	ctx := context.Background()
	deadline := time.Now().Add(promptRecoveryWindow)
	var (
		screen, pressedOn      string
		stableSince, idleSince time.Time
		presses                int
		held                   bool
	)
	for time.Now().Before(deadline) {
		if !o.turnCurrent(taskID, runID, turn) {
			return stalled
		}
		poll := o.timing.promptRecoveryPoll
		status, err := o.agentStatus(ctx, target)
		switch {
		case err != nil:
		case status == "blocked":
			// The prompt opened a dialog; finishTurn parks the task on it.
			return nil
		case status == "working" && !initial:
			// A follow-up reaches a UI that is up, so this is its turn,
			// started after herdr stopped looking.
			return o.awaitTurnEnd(ctx, target)
		case status == "idle" || status == "done":
			if o.answeringFor(taskID) {
				// The answer flow is pressing keys in a dialog.
				stableSince, idleSince = time.Time{}, time.Time{}
				break
			}
			raw, err := o.readVisible(ctx, target)
			if err != nil {
				break
			}
			cur := prompt.Plain(raw)
			// A question herdr does not report would take the Enter as its
			// answer. Hold until it has been answered, for as long as that
			// takes; a prompt shown on screen means the input box is up.
			if !promptOnScreen(cur, text) {
				if d, pending := o.unreportedOn(taskID, runID, raw); d != nil {
					o.parkUnreported(ctx, taskID, runID, d, pending)
					held = true
					stableSince, idleSince = time.Time{}, time.Time{}
					deadline = time.Now().Add(promptRecoveryWindow)
					poll = unreportedPoll
					break
				}
			}
			if held {
				held = false
				o.unreportedGone(ctx, taskID, runID)
			}
			now := time.Now()
			if idleSince.IsZero() {
				idleSince = now
			}
			if stableSince.IsZero() || cur != screen {
				screen, stableSince = cur, now
			}
			settled := now.Sub(stableSince) >= o.timing.screenSettleQuiet && screen != pressedOn
			// A screen that never stops changing (a clock in the status
			// line) must not keep Enter back for good.
			restless := now.Sub(idleSince) >= o.timing.screenSettleMax
			if !settled && !restless {
				break
			}
			if presses > 0 && !promptOnScreen(screen, text) {
				break
			}
			presses++
			pressedOn, stableSince, idleSince = screen, time.Time{}, time.Time{}
			if err := o.sendEnter(ctx, target); err != nil {
				o.log.Warn("resubmit stalled prompt", "task", taskID, "err", err)
				break
			}
			o.timeline(ctx, taskID, runID, "prompt.resubmitted", map[string]any{
				"reason": stalled.Error(), "attempt": presses,
			})
			switch o.awaitTurnStart(ctx, target) {
			case "blocked":
				return nil
			case "working":
				// The turn started on this Enter: the agent took the
				// prompt. finishTurn cannot tell that from the idle that
				// follows once the turn met a dialog (an unreported
				// question this recovery waited behind).
				o.promptEchoed(taskID, runID)
				return o.awaitTurnEnd(ctx, target)
			}
			if !initial {
				// The agent's UI was up when the prompt was typed, so the
				// Enter reached it: either it sent nothing because the input
				// was already empty, or the turn outran the status sampling.
				return stalled
			}
		default:
			// Working (perhaps only startup hooks) or unclassified: nothing to
			// press yet, and the screen must settle again afterwards.
			stableSince, idleSince = time.Time{}, time.Time{}
		}
		if sleepCtx(ctx, poll) != nil {
			return stalled
		}
	}
	return stalled
}

// awaitTurnStart polls for up to resubmitGrace after an Enter and returns the
// first working or blocked status, or "" when neither was seen.
func (o *Orchestrator) awaitTurnStart(ctx context.Context, target string) string {
	deadline := time.Now().Add(o.timing.resubmitGrace)
	for {
		if status, err := o.agentStatus(ctx, target); err == nil && (status == "working" || status == "blocked") {
			return status
		}
		if time.Now().After(deadline) || sleepCtx(ctx, o.timing.turnStartPoll) != nil {
			return ""
		}
	}
}

// awaitTurnEnd waits for a running turn to settle.
func (o *Orchestrator) awaitTurnEnd(ctx context.Context, target string) error {
	_, err := o.client().AgentWait(ctx, herdr.AgentWaitParams{
		Target:    target,
		Until:     []string{"idle", "done", "blocked"},
		TimeoutMS: int(turnTimeout / time.Millisecond),
	})
	return err
}

// sendEnter presses Enter in the agent's pane with a short timeout.
func (o *Orchestrator) sendEnter(ctx context.Context, target string) error {
	ctx, cancel := context.WithTimeout(ctx, agentStatusReadTimeout)
	defer cancel()
	return o.client().AgentSendKeys(ctx, target, []string{"enter"})
}

// promptTailRunes is how much of a prompt's last line promptOnScreen looks for:
// specific enough to be the prompt, short enough to survive an input box that
// cuts or wraps a long line.
const promptTailRunes = 32

// promptOnScreen reports whether screen shows text waiting in an input box: the
// end of its last non-blank line, or a paste placeholder such as Claude's
// "[Pasted text #1 +91 lines]". Whitespace is ignored on both sides because
// agents wrap and indent their input themselves.
func promptOnScreen(screen, text string) bool {
	if strings.Contains(strings.ToLower(screen), "[pasted") {
		return true
	}
	last := ""
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) != "" {
			last = line
		}
	}
	needle := []rune(withoutSpace(last))
	if len(needle) == 0 {
		return false
	}
	if len(needle) > promptTailRunes {
		needle = needle[len(needle)-promptTailRunes:]
	}
	return strings.Contains(withoutSpace(screen), string(needle))
}

// withoutSpace drops every whitespace rune from s.
func withoutSpace(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
}

// errPromptLeftInInput is the stall promptLeftInInput found: the runtime
// answered the prompt as delivered while its text still waits in Codex's
// input box.
var errPromptLeftInInput = &herdr.APIError{
	Code:    "agent_prompt_stalled",
	Message: "the prompt is still in Codex's input box after its turn settled",
}

// codexInputMarker starts the row of Codex's input box, and the first row of
// each prompt Codex echoes into the conversation above it.
const codexInputMarker = "›"

// promptInCodexInput reports whether screen shows text waiting in Codex's input
// box: the rows from the last input marker on hold the end of text, or a paste
// placeholder. A submitted prompt is echoed above the box, which then reads
// "Ask Codex to do anything", so it does not count. drawn is false when the
// screen has no input box (a frame caught mid-redraw, a full-screen view): it
// tells nothing either way.
func promptInCodexInput(screen, text string) (waiting, drawn bool) {
	lines := strings.Split(screen, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if strings.HasPrefix(lines[i], codexInputMarker) {
			return promptOnScreen(strings.Join(lines[i:], "\n"), text), true
		}
	}
	return false, false
}

// promptLeftInInput reports whether a prompt the runtime answered as delivered
// never left Codex's input box. A startup redraw can swallow the Enter while
// the status bounces through working and back to idle, so herdr's wait ends
// as if a turn had run. Newer builds of the built-in terminal host report that
// themselves, but a running host keeps the code it started with, so an older one
// answers as herdr does. The text must stay in the box for promptLeftHold: a
// turn that did start clears it within a redraw. Slash commands are left
// alone, as recoverStalled leaves them.
func (o *Orchestrator) promptLeftInInput(taskID, runID, target, text string, turn int64) bool {
	if o.client() == nil || strings.HasPrefix(strings.TrimSpace(text), "/") || o.runAgentKind(taskID, runID) != transcript.AgentCodex {
		return false
	}
	ctx := context.Background()
	deadline := time.Now().Add(o.timing.promptLeftHold)
	seen := false
	for {
		if !o.turnCurrent(taskID, runID, turn) {
			return false
		}
		if status, err := o.agentStatus(ctx, target); err != nil || (status != "idle" && status != "done") {
			return false
		}
		raw, err := o.readVisible(ctx, target)
		if err != nil {
			return false
		}
		waiting, drawn := promptInCodexInput(prompt.Plain(raw), text)
		if drawn && !waiting {
			return false
		}
		seen = seen || waiting
		if time.Now().After(deadline) {
			return seen
		}
		if sleepCtx(ctx, o.timing.promptRecoveryPoll) != nil {
			return false
		}
	}
}

// codexPromptWaiting reports whether the prompt of a turn still being
// delivered waits in Codex's input box, for applyAgentStatus: the idle it reads
// then is not the end of a turn, and the delivery settles the turn itself
// (promptLeftInInput, recoverStalled, finishTurn).
func (o *Orchestrator) codexPromptWaiting(ctx context.Context, taskID, runID, target string) bool {
	o.mu.Lock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != runID || ar.run.AgentKind != transcript.AgentCodex ||
		ar.deliveringTurn == 0 || ar.deliveringTurn != ar.turnID {
		o.mu.Unlock()
		return false
	}
	text := ar.deliveringText
	o.mu.Unlock()
	if strings.HasPrefix(strings.TrimSpace(text), "/") {
		return false
	}
	raw, err := o.readVisible(ctx, target)
	if err != nil {
		return false
	}
	waiting, _ := promptInCodexInput(prompt.Plain(raw), text)
	return waiting
}

// markDelivering records that turn's prompt is being sent and awaited.
func (o *Orchestrator) markDelivering(taskID, runID string, turn int64, text string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if ar, ok := o.active[taskID]; ok && ar.run.ID == runID {
		ar.deliveringTurn, ar.deliveringText = turn, text
	}
}

// endDelivering clears a mark made by markDelivering.
func (o *Orchestrator) endDelivering(taskID, runID string, turn int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if ar, ok := o.active[taskID]; ok && ar.run.ID == runID && ar.deliveringTurn == turn {
		ar.deliveringTurn, ar.deliveringText = 0, ""
	}
}

// runAgentKind returns the agent kind of runID, "" when it is not active.
func (o *Orchestrator) runAgentKind(taskID, runID string) string {
	o.mu.Lock()
	defer o.mu.Unlock()
	if ar, ok := o.active[taskID]; ok && ar.run.ID == runID {
		return ar.run.AgentKind
	}
	return ""
}

// claimRecovery marks turn of runID as being recovered. It fails when the turn
// is no longer the run's current one.
func (o *Orchestrator) claimRecovery(taskID, runID string, turn int64) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != runID || ar.turnID != turn {
		return false
	}
	ar.recoveringTurn = turn
	return true
}

// releaseRecovery clears a claim made by claimRecovery.
func (o *Orchestrator) releaseRecovery(taskID, runID string, turn int64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if ar, ok := o.active[taskID]; ok && ar.run.ID == runID && ar.recoveringTurn == turn {
		ar.recoveringTurn = 0
	}
}

// recovering reports whether turn of runID is being recovered.
func (o *Orchestrator) recovering(taskID, runID string, turn int64) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	return ok && ar.run.ID == runID && ar.recoveringTurn == turn
}

// turnCurrent reports whether turn is still the latest turn of runID.
func (o *Orchestrator) turnCurrent(taskID, runID string, turn int64) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	return ok && ar.run.ID == runID && ar.turnID == turn
}

// finishTurn applies the settled state of a submitted turn. A status taken in
// while it reads the agent and its screen is newer than what it read (the
// agent went back to work by itself, or the next turn started), so the settle
// is then refused rather than put on top of it, and made again from a fresh
// read: that way no turn end is lost either.
func (o *Orchestrator) finishTurn(taskID string, turn int64, promptErr error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	again := o.settleTurn(ctx, taskID, turn, promptErr, true)
	for again && ctx.Err() == nil {
		again = o.settleTurn(ctx, taskID, turn, promptErr, false)
	}
}

// settleTurn is one attempt of finishTurn. It reports true when a newer status
// was taken in meanwhile and nothing changed.
func (o *Orchestrator) settleTurn(ctx context.Context, taskID string, turn int64, promptErr error, first bool) (again bool) {
	o.mu.Lock()
	ar, ok := o.active[taskID]
	if !ok || ar.turnID != turn {
		o.mu.Unlock()
		return false
	}
	target := ar.run.AgentName
	if target == "" {
		target = ar.run.PaneID
	}
	runID, kind, seq := ar.run.ID, ar.run.AgentKind, ar.statusSeq
	o.mu.Unlock()

	if first && promptErr != nil && !herdr.IsCode(promptErr, "timeout") && !herdr.IsCode(promptErr, "agent_prompt_stalled") {
		o.log.Warn("turn ended with error", "task", taskID, "err", promptErr)
		o.timeline(ctx, taskID, runID, "turn.error", map[string]any{"error": promptErr.Error()})
	}
	status := ""
	if o.client() != nil {
		if a, err := o.client().AgentGet(ctx, target); err == nil {
			status = o.statusOf(ctx, kind, target, a.AgentStatus)
		}
	}
	if status == "" && !first {
		// Nothing newer than the status that refused the last attempt.
		return false
	}
	settle := func(ts model.TaskStatus, rs model.RunStatus) bool {
		err := o.transitionIf(taskID, ts, rs, "", func(ar *activeRun) bool {
			return ar.run.ID == runID && ar.turnID == turn && ar.statusSeq == seq &&
				(ts != model.TaskRunning || !ar.spend.paused)
		})
		return !errors.Is(err, errStaleStatus)
	}
	settled := true
	switch status {
	case "blocked":
		settled = settle(model.TaskNeedsInput, model.RunNeedsInput)
	case "working":
		// A stray event settled us early; leave the run as working. Not when
		// the task was paused at its spend limit since the status was read:
		// it waits for a person, and the interrupted agent's idle settles it.
		// Nor while it is parked on a subagent's request.
		if !o.spendPaused(taskID, runID) && !o.subagentHolds(ctx, taskID, runID, target) {
			settled = settle(model.TaskRunning, model.RunRunning)
		}
	default:
		held, dialogSeen := o.dialogOwnsSettle(taskID, runID, turn)
		if held {
			// An answer is being sent, an unreported question is parked or
			// a watch waits for the brief behind an answered dialog: that
			// path settles the turn. Settling here would show review over
			// a parked question, or for a brief that was never sent.
			o.timeline(ctx, taskID, runID, "turn.settled", map[string]any{
				"agent_status": status, "error": errString(promptErr), "deferred": "dialog",
			})
			return false
		}
		if promptErr == nil && !dialogSeen && (status == "idle" || status == "done") {
			// herdr saw the turn start and end, so the agent took the
			// prompt: no startup dialog is left for it to wait behind,
			// even when the transcript has not echoed it yet. Not so once
			// a dialog came up: herdr's wait then stopped at it (blocked),
			// and an idle read after its answer can be the agent behind
			// the next startup question, or holding the unsent prompt.
			o.promptEchoed(taskID, runID)
		}
		if dialogSeen && (status == "idle" || status == "done") && o.watchAfterDialog(taskID) {
			o.timeline(ctx, taskID, runID, "turn.settled", map[string]any{
				"agent_status": status, "error": errString(promptErr), "deferred": "dialog",
			})
			return false
		}
		// The wait for the prompt ends on the runtime's idle too, and can be
		// here before the status event that would park an unreported question.
		if status == "idle" || status == "done" {
			parked, stale := o.parkIfAsking(ctx, taskID, runID, target, seq)
			if stale {
				return true
			}
			if parked {
				o.timeline(ctx, taskID, runID, "turn.settled", map[string]any{
					"agent_status": status, "error": errString(promptErr), "deferred": "dialog",
				})
				return false
			}
		}
		o.markUsageLimitedFromScreen(ctx, taskID, runID, target, "screen")
		settled = settle(model.TaskReview, model.RunRunning)
	}
	if !settled {
		return true
	}
	cause := errString(promptErr)
	if promptErr == nil && (status == "idle" || status == "done") {
		cause = o.turnError(ctx, taskID, runID, turn)
	}
	// The read above may have used up ctx.
	o.timeline(context.WithoutCancel(ctx), taskID, runID, "turn.settled", map[string]any{"agent_status": status, "error": cause})
	return false
}

// dialogOwnsSettle reports, for finishTurn, whether turn met a dialog after
// its prompt was typed (dialogSeen), after which an idle agent does not prove
// that it took the prompt, and whether a dialog path will then settle the turn
// instead (held: an answer in flight, an unreported question parked, or
// afterDialog watching for the brief). A dialog answered before the prompt
// was typed belongs to an earlier turn and changes nothing.
func (o *Orchestrator) dialogOwnsSettle(taskID, runID string, turn int64) (held, dialogSeen bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != runID || ar.dialogTurn != turn {
		return false, false
	}
	return ar.answering || ar.unreported || ar.holdsSettle(), true
}

// tailTranscript follows the agent's native session log and appends normalized
// messages. Terminal output never enters the conversation; the pane stays in
// herdr and the terminal drawer.
func (o *Orchestrator) tailTranscript(ctx context.Context, ar *activeRun) {
	// Snapshot what the tailer needs once, under o.mu: sweep and reconcile
	// update AgentSessionID in place while this goroutine reads it.
	o.mu.Lock()
	taskSnap, runSnap := ar.task, ar.run
	if o.tr == nil && runSnap.RunnerID == "" {
		o.mu.Unlock()
		return
	}
	runID := ar.run.ID
	taskID := ar.task.ID
	paneID := ar.run.PaneID
	agentKind := ar.run.AgentKind
	session := ar.run.AgentSessionID
	repoPath := ar.task.RepoPath
	configDir := ar.task.AgentConfigDir
	if o.runHome(runSnap) != "" {
		configDir = o.claudeRunReadDir(runSnap, configDir)
	}
	if ar.run.WorktreePath != "" {
		// Claude keys its project transcript directory off the cwd, so the
		// worktree path must be used for lookups and for the tailer's cwd.
		repoPath = ar.run.WorktreePath
	}
	o.mu.Unlock()

	ref := transcript.RunRef{
		AgentKind:       agentKind,
		AgentSessionID:  session,
		RepoPath:        repoPath,
		PaneID:          paneID,
		Cwd:             repoPath,
		ConfigDir:       configDir,
		Since:           contextSince(runSnap),
		PricingProvider: pricingProviderForTaskRun(taskSnap, runSnap),
		ACPLogDir:       acpLogDir(o.localHost(), runSnap),
	}

	var (
		src transcript.Source
		cur transcript.Cursor
		err error
	)
	if runSnap.RunnerID != "" {
		// The log is on the runner the agent runs on.
		ref.ConfigDir = ""
		src, cur, err = o.openRunnerTranscript(ctx, taskSnap, runSnap, ref)
	} else {
		src, cur, err = o.openTranscript(ctx, taskSnap, runSnap, ref)
	}
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		o.log.Info("transcript unavailable", "task", taskID, "agent", agentKind, "err", err)
		o.timeline(ctx, taskID, runID, "transcript.unavailable", map[string]any{"error": err.Error()})
		return
	}
	defer src.Close()

	var lastTouch time.Time
	var lastUsage usageReport
	var haveUsage bool
	var usageAt, subagentsAt time.Time
	maskWait := false
	// Runs before src.Close, whichever way the loop below returns.
	defer func() { o.recordExitUsage(ar, taskID, runID, src, lastUsage, haveUsage) }()
	ticker := time.NewTicker(o.timing.tailTick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		if o.maskBlocked(ctx, taskSnap.ProjectID) {
			// The masker cannot open the project's values: leave the log
			// where it is and read on once the key opens.
			if !maskWait {
				maskWait = true
				o.log.Info("transcript waits for the secrets key", "task", taskID, "run", runID)
			}
			continue
		}
		maskWait = false
		msgs, next, err := src.Read(ctx, cur)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			o.log.Warn("transcript read", "task", taskID, "err", err)
			continue
		}
		cur = next
		if runSnap.Resumed {
			// The log is read from its start, and a resumed attempt shares it
			// with the attempt before it: skip what that attempt wrote.
			msgs = messagesSince(msgs, runSnap.StartedAt)
		}
		if len(msgs) > 0 {
			// Before anything reads the content: stored rows, search and the
			// artifact/learning parsers all see the masked text.
			o.maskerFor(ctx, taskSnap.ProjectID).MaskMessages(msgs)
		}
		// The project's modules are read once per batch, and only for a
		// reply that carries a block one of them owns.
		var mods *modules.Set
		moduleOff := func(key string) bool {
			if mods == nil {
				set := o.projectModules(ctx, taskSnap.ProjectID)
				mods = &set
			}
			return !mods.On(key)
		}
		for _, m := range msgs {
			// An error message from the agent CLI can be the only place a
			// usage limit is reported (OpenCode reports rate limits so).
			atLimit := m.Kind == model.KindError && m.Role == model.RoleSystem && m.ToolName == model.ErrorUsageLimit
			if !atLimit && m.Kind == model.KindError && (m.Role == model.RoleSystem || m.Role == model.RoleAssistant) && isUsageLimitText(m.Content) {
				o.markUsageLimitedRun(ctx, taskID, runID, "transcript", usageLimitSnippet(m.Content))
			}
			// The platform records what it sends. Native transcripts echo the
			// same user turn, so keep the local copy and drop the echo.
			if m.Role == model.RoleUser && m.Kind == model.KindText {
				o.promptEchoed(taskID, runID)
				continue
			}
			// Artifact and learning blocks are control data for the platform,
			// not part of the agent's visible reply. Strip complete blocks
			// before storing the message and feed the originals to the parsers.
			// A block whose module is off in the project is not control data:
			// it stays in the reply, nothing is filed, and heldBlocks says so
			// under it.
			// That is final: when the log is read again after the module was
			// switched on, a block the stored reply still shows stays there.
			// The other way round, a block handled while its module was on is
			// stripped again without a word.
			// The answer to a question carries none: a block in it is text.
			isAgentReply := m.Role == model.RoleAssistant && !taskSnap.IsQuestion()
			reply := replyRef{runID: runID, sourceKey: m.SourceKey, at: m.CreatedAt}
			var held []string
			stripped := false
			// takeBlocks strips the module's blocks from m and returns the
			// text to capture them from, "" when there is nothing to capture.
			takeBlocks := func(module string, complete func(string) bool, strip func(string) string) string {
				if !isAgentReply || m.Partial || !complete(m.Content) || o.blockHeldBefore(ctx, runID, m.SourceKey, complete) {
					return ""
				}
				off := moduleOff(module)
				if off && !o.replyCaptured(ctx, reply, module) {
					held = append(held, module)
					return ""
				}
				text := m.Content
				m.Content, stripped = strip(text), true
				if off {
					return ""
				}
				return text
			}
			artifactText := takeBlocks(modules.Artifacts, artifacts.Complete, func(s string) string {
				clean, _ := artifacts.Extract(s)
				return clean
			})
			learningText := takeBlocks(modules.Library, learnings.Complete, func(s string) string {
				clean, _ := learnings.Extract(s)
				return clean
			})
			// A roster proposal is only control data in a project-setup task;
			// anywhere else the block stays part of the reply.
			setupText := ""
			if isAgentReply && !m.Partial && agentsetup.Complete(m.Content) && o.isAgentSetupTask(ctx, taskID) {
				clean, _, _ := agentsetup.Extract(m.Content)
				setupText = m.Content
				m.Content, stripped = clean, true
			}
			// Subtask blocks are control data only while delegation is on;
			// with it off the block stays part of the visible reply.
			subtaskText := ""
			if isAgentReply && !m.Partial && o.conf().Agents.SubtasksEnabled() && subtasks.Complete(m.Content) {
				clean, _ := subtasks.Extract(m.Content)
				subtaskText = m.Content
				m.Content, stripped = clean, true
			}
			// Issue blocks file follow-up work in the project backlog.
			issueText := takeBlocks(modules.Issues, issuespkg.Complete, func(s string) string {
				clean, _ := issuespkg.Extract(s)
				return clean
			})
			capture := func() {
				if artifactText != "" {
					o.captureArtifacts(ctx, taskID, reply, artifactText)
				}
				if learningText != "" {
					o.captureLearnings(ctx, taskID, runID, learningText)
					o.markReplyCaptured(ctx, reply, modules.Library)
				}
				if setupText != "" {
					o.captureAgentSetup(ctx, taskID, runID, m.SourceKey, setupText)
				}
				if subtaskText != "" {
					o.captureSubtasksFrom(ctx, taskID, runID, m.SourceKey, subtaskText)
				}
				if issueText != "" {
					o.captureIssues(ctx, taskID, runID, issueText)
					o.markReplyCaptured(ctx, reply, modules.Issues)
				}
			}
			if stripped && strings.TrimSpace(m.Content) == "" {
				capture()
				continue
			}
			m.RunID = runID
			m.Seq = 0
			seq, inserted, err := o.st.InsertMessage(ctx, m)
			if err != nil {
				o.log.Warn("append message", "task", taskID, "err", err)
				continue
			}
			o.publish(events.MessageAppended, taskID, runID, seq)
			if atLimit && inserted {
				o.limitStored(ctx, taskID, runID, m.Content)
			}
			if inserted {
				// Only a reply read for the first time: a restart reads the
				// log again, and a block held then needs no second word.
				o.heldBlocks(ctx, taskID, runID, held)
			}
			capture()
			// Keep run.last_activity_at moving during a turn. Throttled, and
			// persisted outside o.mu with a narrow UPDATE so a concurrent
			// transition cannot be clobbered.
			if time.Since(lastTouch) < activityTouchInterval {
				continue
			}
			lastTouch = time.Now()
			if at, ok := o.touchActivity(taskID, runID); ok {
				if err := o.st.TouchRun(ctx, runID, at); err != nil {
					o.log.Debug("touch run activity", "run", runID, "err", err)
				}
			}
		}
		// Usage is read after the source has consumed the new records, so the
		// cached last report is already up to date.
		o.recordUsage(ctx, taskID, runID, src, &lastUsage, &haveUsage, &usageAt)
		// So is the background work: it decides review versus waiting.
		o.syncBackground(ctx, taskID, runID, src)
		o.watchSubagents(ctx, taskID, runID, &subagentsAt)
		if slices.ContainsFunc(msgs, func(m model.Message) bool {
			return m.Kind == model.KindToolUse && transcript.AsksPerson(runSnap.AgentKind, m.ToolName)
		}) {
			o.questionLogged(taskID, runID)
		}
	}
}

// openTranscript waits for the run's native session log and opens it,
// returning the cursor to tail from. It polls herdr for the agent session id
// (a first-run dialog can change it) and the disk for the log until one is
// found or the run ends. A sessionless Codex or Agy run (started from the
// built-in terminal host, which has no session hook) is found by its brief;
// a Claude or OpenCode run without a session id (started before Delta Agent chose
// them) is recovered by its brief instead. When the log is still missing
// nativeTranscriptWait after the agent took its brief, it says so once in the
// conversation, with how to watch the agent, and keeps looking at a slower
// pace.
func (o *Orchestrator) openTranscript(ctx context.Context, task model.Task, run model.Run, ref transcript.RunRef) (transcript.Source, transcript.Cursor, error) {
	taskID, runID := task.ID, run.ID
	tr := o.transcriptsOf(run)
	if !tr.Native(ref.AgentKind) {
		src, err := tr.For(ref)
		return src, transcript.Cursor{}, err
	}
	// After a restart, keep tailing a log already found under another
	// account; the mismatch was reported when it was found.
	elsewhere := false
	if dir, ok := loggedClaudeDirElsewhere(ref, run); ok {
		ref.ConfigDir, elsewhere = dir, true
	}
	deadline := time.Now().Add(nativeTranscriptWait)
	interval := o.timing.transcriptPoll
	for {
		if ref.AgentSessionID == "" && (ref.AgentKind == transcript.AgentCodex || ref.AgentKind == transcript.AgentAgy) {
			// The built-in terminal host has no herdr SessionStart hook, and a
			// fresh codex or agy process chooses its own session id. Find its
			// log by the brief Delta Agent typed, then tail it like any other run.
			var session, path string
			var findErr error
			if ref.AgentKind == transcript.AgentAgy {
				session, path, findErr = transcript.FindAgySessionByPrompt(tr.Home(), ref.RepoPath, task.Prompt, run.StartedAt, time.Time{})
			} else {
				session, path, findErr = transcript.FindCodexSessionByPrompt(tr.Home(), ref.RepoPath, task.Prompt, run.StartedAt, time.Time{})
			}
			if findErr == nil && session != "" {
				ref.AgentSessionID = session
				o.recordTranscript(ctx, taskID, runID, session, path)
			}
		}
		if ref.AgentSessionID != "" {
			if path, ok := detectRunTranscript(tr, ref); ok {
				o.recordTranscript(ctx, taskID, runID, ref.AgentSessionID, path)
				src, err := tr.For(ref)
				if err == nil && ref.AgentKind == transcript.AgentClaude && !elsewhere {
					go o.watchClaudeOwner(ctx, taskID, runID, ref, path)
				}
				return src, transcript.Cursor{}, err
			}
			// The log may be under another account: a shell function or
			// alias named claude can drop CLAUDE_CONFIG_DIR. Say so and
			// tail it from there.
			// A home in the sandbox has no other account to look under.
			if !elsewhere && !run.Sandbox.ApartHome() && time.Now().After(deadline) {
				if actual, path, ok := o.findClaudeLogElsewhere(ctx, ref); ok {
					if !o.taskHasHeldClaudeLogin(ctx, task) {
						selected := o.claudeAccountForDir(ctx, selectedClaudeDir(ref))
						o.warnClaudeAccountMismatch(ctx, taskID, runID, selected, actual, path, "log")
					}
					ref.ConfigDir, elsewhere = actual.ConfigDir, true
					continue
				}
			}
		} else if ref.AgentKind == transcript.AgentClaude || ref.AgentKind == transcript.AgentOpenCode || ref.AgentKind == transcript.AgentAgy || tr.Native(ref.AgentKind) {
			if rec, err := o.recoverTranscript(ctx, task, run, time.Time{}); err == nil {
				o.recordTranscript(ctx, taskID, runID, rec.session, rec.path)
				return rec.src, rec.cur, nil
			}
		}
		if o.hasPendingInitial(taskID) {
			// No log is due before the agent has its brief.
			deadline = time.Now().Add(nativeTranscriptWait)
		}
		if interval == o.timing.transcriptPoll && time.Now().After(deadline) {
			interval = o.timing.transcriptSlowPoll
			o.log.Info("native transcript not found yet; still looking",
				"task", taskID, "agent", ref.AgentKind, "session", ref.AgentSessionID)
			o.timeline(ctx, taskID, runID, "transcript.missing", map[string]any{"session": ref.AgentSessionID})
			o.appendStatusLine(ctx, taskID, runID, o.missingTranscriptNotice(taskID, ref.AgentKind))
		}
		if o.client() != nil && ref.PaneID != "" {
			if a, err := o.routeOf(run.Transport).status(ctx, ref.PaneID); err == nil {
				if sid := sessionID(*a); sid != "" && sid != ref.AgentSessionID {
					ref.AgentSessionID = sid
					o.log.Info("agent session id changed", "task", taskID, "session", sid)
					o.recordTranscript(ctx, taskID, runID, sid, "")
					continue
				}
			}
		}
		select {
		case <-ctx.Done():
			return nil, transcript.Cursor{}, ctx.Err()
		case <-time.After(interval):
		}
	}
}

// missingTranscriptNotice tells the human why the conversation is empty and
// where the agent can still be watched.
func (o *Orchestrator) missingTranscriptNotice(taskID, kind string) statusLine {
	label := kind
	if spec, ok := agentSpecFor(kind); ok {
		label = spec.Label
	}
	cfg := o.conf()
	if cfg.Runtime.Direct() {
		return sayStatus(msgTranscriptMissingDirect, i18n.Args{"agent": label, "task": taskID})
	}
	return sayStatus(msgTranscriptMissing, i18n.Args{
		"agent": label, "session": cfg.Herdr.Session, "workspace": WorkspaceLabel(taskID),
	})
}

// detectRunTranscript finds a run's log with tr, the registry for the run's
// home.
func detectRunTranscript(tr *transcript.Registry, ref transcript.RunRef) (string, bool) {
	if tr != nil {
		if path, ok := tr.DetectLog(ref); ok {
			return path, true
		}
		return detectNativeTranscript(tr.HomeDir(), ref)
	}
	return detectNativeTranscript("", ref)
}

// detectNativeTranscript probes whether a native source is readable for the
// session and returns its path. It only answers "is the log there yet"; the
// registry still owns the native/fallback choice. home is the registry's
// explicit home (the agent user's home view or container home), or empty for
// the process's own home (honouring XDG_DATA_HOME for OpenCode).
func detectNativeTranscript(home string, ref transcript.RunRef) (string, bool) {
	switch ref.AgentKind {
	case transcript.AgentClaude:
		if dir := strings.TrimSpace(ref.ConfigDir); dir != "" {
			path, err := transcript.DetectClaudeLogIn(dir, ref.RepoPath, ref.AgentSessionID)
			return path, err == nil
		}
		path, err := transcript.DetectClaudeLog(home, ref.RepoPath, ref.AgentSessionID)
		return path, err == nil
	case transcript.AgentCodex:
		path, err := transcript.DetectCodexLog(home, ref.RepoPath, ref.AgentSessionID)
		return path, err == nil
	case transcript.AgentOpenCode:
		path, err := transcript.DetectOpenCodeDB(home, ref.RepoPath, ref.AgentSessionID)
		return path, err == nil
	case transcript.AgentAgy:
		path, err := transcript.DetectAgyLog(home, ref.RepoPath, ref.AgentSessionID)
		return path, err == nil
	}
	return "", false
}

// recordTranscript persists the live run's agent session id and transcript path
// when the tailer observes a new value (a first-run dialog can replace the
// session id captured at launch).
func (o *Orchestrator) recordTranscript(ctx context.Context, taskID, runID, session, path string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	cur, ok := o.active[taskID]
	if !ok || cur.run.ID != runID {
		return
	}
	changed := false
	if session != "" && cur.run.AgentSessionID != session {
		cur.run.AgentSessionID = session
		changed = true
	}
	if path != "" && cur.run.TranscriptPath != path {
		cur.run.TranscriptPath = path
		changed = true
	}
	if !changed {
		return
	}
	if err := o.st.UpdateRun(ctx, cur.run); err != nil {
		o.log.Debug("save transcript location", "task", taskID, "run", runID, "err", err)
	}
}

// recordUsage persists a source's latest token/cost report and the run's
// context figures. The first non-zero report is written immediately; later
// reports are throttled so a busy turn does not write on every read. A zero
// report is ignored: a resumed source whose log has not been flushed yet must
// not erase the seeded totals. Usage errors never fail the tail loop.
func (o *Orchestrator) recordUsage(ctx context.Context, taskID, runID string, src transcript.Source, last *usageReport, have *bool, at *time.Time) {
	reader, ok := src.(transcript.UsageReader)
	if !ok {
		return
	}
	u, err := reader.Usage(ctx)
	if err != nil {
		o.log.Debug("transcript usage", "task", taskID, "err", err)
		return
	}
	o.noteLastCall(taskID, runID, u.Last)
	report := reportOf(u)
	if report.usage == (model.Usage{}) {
		return
	}
	if *have && report.same(*last) {
		return
	}
	if *have && time.Since(*at) < usagePersistInterval {
		return
	}
	if !o.storeUsage(ctx, taskID, runID, report) {
		return
	}
	*last = report
	*have = true
	*at = time.Now()
	// The recorded cost moved: compare the task with its task limit.
	o.enforceTaskSpend(ctx, taskID, runID)
}

// noteLastCall keeps the newest model call on the live run, read unthrottled
// on every tick: a handback preview shows how long ago it was and how large
// its prompt is. A report without a call keeps the one noted before.
func (o *Orchestrator) noteLastCall(taskID, runID string, last transcript.LastCall) {
	if last.Prompt <= 0 {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if ar, ok := o.active[taskID]; ok && ar.run.ID == runID {
		ar.lastCall = last
	}
}

// recordExitUsage takes the last usage readings once the tailer stops because
// its run ended. recordUsage throttles its writes, so the report as the run
// ended may not be stored yet; it is stored now. Claude Code appends its
// closing totals, the only place it reports a cost, as its process exits,
// which is after the run has ended here, so a source that writes such a record
// is read every exitUsagePoll until it lands or exitUsageWait runs out. Only a
// reading that includes it is stored then: without it (a killed agent), a
// later reading could hold the calls of a retry already resuming the session.
// A shutdown or a run attached anew skips all this: the agent keeps running
// in herdr.
func (o *Orchestrator) recordExitUsage(ar *activeRun, taskID, runID string, src transcript.Source, last usageReport, have bool) {
	if _, ok := src.(transcript.UsageReader); !ok {
		return
	}
	o.mu.Lock()
	ended := ar.ended && !o.closed
	if ended {
		o.exitUsageWG.Add(1)
	}
	o.mu.Unlock()
	if !ended {
		return
	}
	defer o.exitUsageWG.Done()

	ctx := o.schedCtx
	store := func(u transcript.Usage) {
		report := reportOf(u)
		if report.usage == (model.Usage{}) || (have && report.same(last)) || ctx.Err() != nil {
			return
		}
		if o.storeUsage(ctx, taskID, runID, report) {
			last, have = report, true
		}
	}
	u, closed, err := readRunUsage(ctx, src)
	if err != nil {
		o.log.Debug("transcript usage at run end", "task", taskID, "err", err)
	} else {
		store(u)
	}
	if _, closes := src.(transcript.ExitUsageReader); !closes || (err == nil && closed) {
		return
	}
	wait, cancel := context.WithTimeout(ctx, exitUsageWait)
	defer cancel()
	for {
		select {
		case <-wait.Done():
			o.log.Debug("no closing usage record", "task", taskID, "run", runID)
			return
		case <-time.After(exitUsagePoll):
		}
		if u, closed, err := readRunUsage(wait, src); err == nil && closed {
			store(u)
			return
		}
	}
}

// readRunUsage reads a source's usage and whether it is final: for an
// ExitUsageReader, that its closing record has landed; for any other source,
// always.
func readRunUsage(ctx context.Context, src transcript.Source) (transcript.Usage, bool, error) {
	if r, ok := src.(transcript.ExitUsageReader); ok {
		return r.ExitUsage(ctx)
	}
	if r, ok := src.(transcript.UsageReader); ok {
		u, err := r.Usage(ctx)
		return u, true, err
	}
	return transcript.Usage{}, true, nil
}

// runUsage converts a transcript usage report to the stored form.
func runUsage(u transcript.Usage) model.Usage {
	return model.Usage{
		Input:         u.Input,
		Output:        u.Output,
		Reasoning:     u.Reasoning,
		CacheRead:     u.CacheRead,
		CacheWrite:    u.CacheWrite,
		CostUSD:       u.CostUSD,
		Model:         u.Model,
		ContextWindow: u.ContextWindow,
	}
}

// storeUsage persists a run's usage and, when the report has them, its
// context figures, mirrors them on the live run and publishes run.updated.
// It reports whether the usage write succeeded; a context figures write that
// fails is logged and tried again with the next report.
func (o *Orchestrator) storeUsage(ctx context.Context, taskID, runID string, report usageReport) bool {
	usage := report.usage
	if err := o.st.SetRunUsage(ctx, runID, usage); err != nil {
		o.log.Warn("persist run usage", "task", taskID, "run", runID, "err", err)
		return false
	}
	if report.context != nil {
		if err := o.st.SetRunContext(ctx, runID, *report.context); err != nil {
			o.log.Warn("persist run context", "task", taskID, "run", runID, "err", err)
		}
	}
	stored, err := o.st.GetRun(ctx, runID)
	if err != nil {
		o.log.Debug("reload run usage", "run", runID, "err", err)
	}
	o.mu.Lock()
	if cur, ok := o.active[taskID]; ok && cur.run.ID == runID {
		if stored != nil && stored.Usage != nil {
			cur.run.Usage = stored.Usage
		} else {
			copied := usage
			cur.run.Usage = &copied
		}
		if stored != nil && stored.Context != nil {
			cur.run.Context = stored.Context
		} else if report.context != nil {
			copied := *report.context
			cur.run.Context = &copied
		}
	}
	o.mu.Unlock()
	o.publish(events.RunUpdated, taskID, runID, 0)
	return true
}

// touchActivity records message activity on the live run under o.mu and
// returns the timestamp to persist outside the lock. Callers must not hold
// o.mu.
func (o *Orchestrator) touchActivity(taskID, runID string) (time.Time, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	ar, ok := o.active[taskID]
	if !ok || ar.run.ID != runID {
		return time.Time{}, false
	}
	now := time.Now().UTC()
	ar.run.LastActivityAt = now
	return now, true
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
