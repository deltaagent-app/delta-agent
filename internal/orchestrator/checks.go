package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Project checks: commands the operator defines (for example `make verify`)
// that run in a task's working directory when a turn settles into review, or
// when a human asks. A check never changes task status, never ticks a rubric
// criterion and never marks a task done; its result is shown beside the
// rubric.
//
// Concurrency model:
//   - Checks of one task run one after another as a batch; at most
//     maxConcurrentCheckTasks batches execute at once on each machine (this
//     one, and each remote runner, where a runner task's checks run) and the
//     rest wait for a slot.
//   - Every task status change bumps the task's check generation and cancels
//     its batch (killing the running command's process group). A settle into
//     review claims a new generation under o.mu, and its batch registers only
//     if no other change happened in between. checkRunner.mu is a leaf lock:
//     it is taken inside o.mu and never takes another lock or does I/O.
//   - The store is only touched for short writes; no transaction or lock is
//     held while a command runs.

const (
	defaultCheckTimeoutSeconds = 600
	maxCheckTimeoutSeconds     = 6 * 60 * 60
	maxCheckName               = 80
	maxCheckCommand            = 4000
	// maxCheckOutput is how much combined output is kept per execution: the
	// tail, where a failure usually is.
	maxCheckOutput = 64 << 10
	// maxConcurrentCheckTasks bounds how many tasks run checks at once.
	maxConcurrentCheckTasks = 2
	// checkStoreTimeout bounds each store write made by the runner.
	checkStoreTimeout = 5 * time.Second
	// checkCloseWait bounds how long Close waits for killed checks to record
	// their result.
	checkCloseWait = 10 * time.Second
)

// Cancellation causes. The message is stored as the run's reason.
var (
	errChecksSuperseded = errors.New("superseded by a newer run of the checks")
	errChecksNewAttempt = errors.New("a new attempt started")
	errChecksStopped    = errors.New("the task was stopped")
	errChecksShutdown   = errors.New("interrupted")
	// errChecksStale reports that the task changed between claiming a check
	// generation and registering the batch.
	errChecksStale = errors.New("the task changed before its checks started")
)

// checksLeftCause is the cancellation cause for a task moving to status.
func checksLeftCause(status model.TaskStatus) error {
	switch status {
	case model.TaskStopped:
		return errChecksStopped
	case model.TaskRunning, model.TaskNeedsInput, model.TaskStarting:
		return errors.New("the task went back to work")
	case model.TaskWaiting:
		return errors.New("the task is waiting on background work")
	default:
		return fmt.Errorf("the task moved to %s", status)
	}
}

// checkRunner tracks in-flight check batches per task.
type checkRunner struct {
	mu      sync.Mutex
	gen     map[string]uint64
	batches map[string]*checkBatch
	closed  bool
	// slots bounds the batches running on this machine, runnerSlots those on
	// each remote runner (by runner id), made when first needed.
	slots       chan struct{}
	runnerSlots map[string]chan struct{}
	wg          sync.WaitGroup
}

type checkBatch struct {
	cancel context.CancelCauseFunc
}

func newCheckRunner() *checkRunner {
	return &checkRunner{
		gen:         make(map[string]uint64),
		batches:     make(map[string]*checkBatch),
		slots:       make(chan struct{}, maxConcurrentCheckTasks),
		runnerSlots: make(map[string]chan struct{}),
	}
}

// slotsFor is the slot pool of the machine a batch runs on: runnerID, or ""
// for this one. A runner's checks use the runner's CPU, so they never wait
// for, or hold back, this machine's.
func (r *checkRunner) slotsFor(runnerID string) chan struct{} {
	if runnerID == "" {
		return r.slots
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	slots := r.runnerSlots[runnerID]
	if slots == nil {
		slots = make(chan struct{}, maxConcurrentCheckTasks)
		r.runnerSlots[runnerID] = slots
	}
	return slots
}

// bump starts a new generation for a task, cancelling any batch in flight
// with cause. It returns the new generation. Safe under o.mu.
func (r *checkRunner) bump(taskID string, cause error) uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gen[taskID]++
	if b := r.batches[taskID]; b != nil {
		b.cancel(cause)
		delete(r.batches, taskID)
	}
	return r.gen[taskID]
}

// register installs a new batch for a task when gen is still current. The
// returned context is cancelled by the next bump or by close.
func (r *checkRunner) register(taskID string, gen uint64) (context.Context, *checkBatch, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.gen[taskID] != gen {
		return nil, nil, false
	}
	if old := r.batches[taskID]; old != nil {
		old.cancel(errChecksSuperseded)
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	b := &checkBatch{cancel: cancel}
	r.batches[taskID] = b
	r.wg.Add(1)
	return ctx, b, true
}

// release forgets a finished batch.
func (r *checkRunner) release(taskID string, b *checkBatch) {
	r.mu.Lock()
	if r.batches[taskID] == b {
		delete(r.batches, taskID)
	}
	r.mu.Unlock()
	b.cancel(nil)
	r.wg.Done()
}

// running reports whether a task has a batch in flight.
func (r *checkRunner) running(taskID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.batches[taskID] != nil
}

// close cancels every batch and waits (bounded) for them to record their
// result. It is safe to call twice.
func (r *checkRunner) close() {
	r.mu.Lock()
	r.closed = true
	for id, b := range r.batches {
		b.cancel(errChecksShutdown)
		delete(r.batches, id)
	}
	r.mu.Unlock()
	done := make(chan struct{})
	go func() {
		r.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(checkCloseWait):
	}
}

// cancelChecks cancels a task's checks in flight. Safe under o.mu.
func (o *Orchestrator) cancelChecks(taskID string, cause error) {
	o.checks.bump(taskID, cause)
}

// --- definitions -----------------------------------------------------------

// CheckInput is a create/update payload for a check definition.
type CheckInput struct {
	Name           *string `json:"name"`
	Command        *string `json:"command"`
	TimeoutSeconds *int    `json:"timeout_seconds"`
	Enabled        *bool   `json:"enabled"`
	RunOnReview    *bool   `json:"run_on_review"`
}

// ListChecks returns one project's check definitions in run order.
func (o *Orchestrator) ListChecks(ctx context.Context, projectID string) ([]model.Check, error) {
	return o.st.ListChecks(ctx, store.CheckFilter{ProjectID: projectID})
}

// GetCheck returns one check definition.
func (o *Orchestrator) GetCheck(ctx context.Context, id string) (*model.Check, error) {
	c, err := o.st.GetCheck(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: check %s", ErrNotFound, id)
		}
		return nil, err
	}
	return c, nil
}

// CreateCheck validates and stores a check definition. New checks are
// enabled and run on review unless the input says otherwise.
func (o *Orchestrator) CreateCheck(ctx context.Context, projectID string, in CheckInput) (*model.Check, error) {
	return o.createCheck(ctx, "", projectID, in)
}

// newCheck is a check before anything about it is chosen.
func newCheck(projectID string) model.Check {
	return model.Check{
		ProjectID:      projectID,
		TimeoutSeconds: defaultCheckTimeoutSeconds,
		Enabled:        true,
		RunOnReview:    true,
	}
}

// createCheck is CreateCheck under a given id, once; "" picks one.
func (o *Orchestrator) createCheck(ctx context.Context, id, projectID string, in CheckInput) (*model.Check, error) {
	// A check only ever runs for its own project's tasks, so an unfiled one
	// would never run.
	if strings.TrimSpace(projectID) == "" {
		return nil, fmt.Errorf("%w: a check belongs to a project; send X-Platform-Project", ErrInvalid)
	}
	if _, err := o.projectFor(ctx, projectID); err != nil {
		return nil, err
	}
	o.definitions.Lock()
	defer o.definitions.Unlock()
	if id != "" {
		if made, err := o.st.GetCheck(ctx, id); err == nil || !errors.Is(err, store.ErrNotFound) {
			return made, err
		}
	}
	c := newCheck(projectID)
	c.ID = id
	applyCheckInput(&c, in)
	if err := o.validateCheck(ctx, c); err != nil {
		return nil, err
	}
	return o.st.CreateCheck(ctx, c)
}

// UpdateCheck applies a partial update. Runs already queued keep the
// definition they snapshotted.
func (o *Orchestrator) UpdateCheck(ctx context.Context, id string, in CheckInput) (*model.Check, error) {
	return o.updateCheck(ctx, id, in, nil)
}

// updateCheck is UpdateCheck, unless ok refuses the check as it is now.
func (o *Orchestrator) updateCheck(ctx context.Context, id string, in CheckInput, ok func(now model.Check) error) (*model.Check, error) {
	o.definitions.Lock()
	defer o.definitions.Unlock()
	c, err := o.GetCheck(ctx, id)
	if err != nil {
		return nil, err
	}
	if ok != nil {
		if err := ok(*c); err != nil {
			return nil, err
		}
	}
	applyCheckInput(c, in)
	if err := o.validateCheck(ctx, *c); err != nil {
		return nil, err
	}
	// The row was read with its previous updated_at; stamp the edit so the
	// store does not write the old value back and hide the change.
	c.UpdatedAt = time.Now().UTC()
	updated, err := o.st.UpdateCheck(ctx, *c)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, fmt.Errorf("%w: check %s", ErrNotFound, id)
		}
		return nil, err
	}
	return updated, nil
}

// DeleteCheck removes a definition. Task results keep their snapshot, and a
// rubric criterion bound to it simply shows no result.
func (o *Orchestrator) DeleteCheck(ctx context.Context, id string) error {
	if err := o.st.DeleteCheck(ctx, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: check %s", ErrNotFound, id)
		}
		return err
	}
	return nil
}

func applyCheckInput(c *model.Check, in CheckInput) {
	if in.Name != nil {
		c.Name = strings.TrimSpace(*in.Name)
	}
	if in.Command != nil {
		c.Command = strings.TrimSpace(*in.Command)
	}
	if in.TimeoutSeconds != nil {
		c.TimeoutSeconds = *in.TimeoutSeconds
		if c.TimeoutSeconds == 0 {
			c.TimeoutSeconds = defaultCheckTimeoutSeconds
		}
	}
	if in.Enabled != nil {
		c.Enabled = *in.Enabled
	}
	if in.RunOnReview != nil {
		c.RunOnReview = *in.RunOnReview
	}
}

func (o *Orchestrator) validateCheck(ctx context.Context, c model.Check) error {
	if c.Name == "" {
		return fmt.Errorf("%w: check name is required", ErrInvalid)
	}
	if len([]rune(c.Name)) > maxCheckName {
		return fmt.Errorf("%w: check name is longer than %d characters", ErrInvalid, maxCheckName)
	}
	if c.Command == "" {
		return fmt.Errorf("%w: check command is required", ErrInvalid)
	}
	if len(c.Command) > maxCheckCommand {
		return fmt.Errorf("%w: check command is longer than %d bytes", ErrInvalid, maxCheckCommand)
	}
	if strings.ContainsRune(c.Command, 0) {
		return fmt.Errorf("%w: check command contains a NUL byte", ErrInvalid)
	}
	if c.TimeoutSeconds < 1 || c.TimeoutSeconds > maxCheckTimeoutSeconds {
		return fmt.Errorf("%w: check timeout must be between 1 and %d seconds", ErrInvalid, maxCheckTimeoutSeconds)
	}
	// Names identify a check in the timeline and in a failure sent to the
	// agent, so they are unique within a project.
	existing, err := o.st.ListChecks(ctx, store.CheckFilter{ProjectID: c.ProjectID})
	if err != nil {
		return err
	}
	for _, other := range existing {
		if other.ID != c.ID && strings.EqualFold(other.Name, c.Name) {
			return fmt.Errorf("%w: a check named %q already exists", ErrInvalid, other.Name)
		}
	}
	return nil
}

// --- execution -------------------------------------------------------------

// checkSelection picks which definitions a batch runs.
type checkSelection struct {
	source  string // model.CheckSourceReview or model.CheckSourceManual
	checkID string // manual: one check; empty runs every enabled check
	// enabledOnly refuses a check that is switched off, also by its id.
	enabledOnly bool
	// action is the action of an Agent thread that asked for them.
	action string
}

// RunChecksInput is the payload of POST /api/tasks/{id}/checks/run.
type RunChecksInput struct {
	// CheckID runs one check (even a disabled one); empty runs every enabled
	// check of the task's project.
	CheckID string `json:"check_id"`
}

// RunChecks runs a task's checks on request. It is allowed while the task is
// in review, stopped or failed: a working agent would change the directory
// under the command, a queued task has nothing to check and a done task's
// review is closed. It replaces any checks still in flight for the task.
func (o *Orchestrator) RunChecks(ctx context.Context, taskID string, in RunChecksInput) (*model.TaskView, error) {
	if err := o.runChecks(ctx, taskID, checkSelection{
		source: model.CheckSourceManual, checkID: strings.TrimSpace(in.CheckID),
	}); err != nil {
		return nil, err
	}
	return o.GetTask(ctx, taskID)
}

// runChecks is RunChecks for a person and for an agent of Agent mode.
func (o *Orchestrator) runChecks(ctx context.Context, taskID string, sel checkSelection) error {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return fmt.Errorf("%w: task %s", ErrNotFound, taskID)
		}
		return err
	}
	if task == nil {
		return fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	if err := o.checksAllowed(taskID, task.Status); err != nil {
		return err
	}
	gen := o.checks.bump(taskID, errChecksSuperseded)
	if _, err := o.queueChecks(ctx, taskID, gen, sel); err != nil {
		if errors.Is(err, errChecksStale) {
			return conflict("task %s changed while its checks were queued; try again", taskID)
		}
		return err
	}
	// Re-check after registering: a start or a reply that landed meanwhile
	// either bumped the generation (and cancelled the batch) or is visible
	// now.
	if err := o.checksAllowed(taskID, ""); err != nil {
		o.cancelChecks(taskID, checksLeftCause(model.TaskRunning))
		return err
	}
	return nil
}

// checksAllowed refuses a manual run while the task is queued, starting,
// working or done. durable is the stored status; the in-memory state of a
// live run or start attempt wins over it.
func (o *Orchestrator) checksAllowed(taskID string, durable model.TaskStatus) error {
	o.mu.Lock()
	_, starting := o.starting[taskID]
	status := durable
	if ar, ok := o.active[taskID]; ok {
		status = ar.task.Status
	}
	o.mu.Unlock()
	if starting {
		return conflict("task %s is starting; its checks run when the turn settles into review", taskID)
	}
	switch status {
	case model.TaskQueued:
		return conflict("task %s has not run yet; its checks run when a turn settles into review", taskID)
	case model.TaskDone:
		return conflict("task %s is done; its review is closed", taskID)
	}
	if status.Active() {
		return conflict("task %s is %s; its checks run when the turn settles into review", taskID, status)
	}
	return nil
}

// startReviewChecks runs the project's run_on_review checks for a task that
// just settled into review. gen is the generation the transition claimed; a
// later status change makes it stale and nothing runs.
func (o *Orchestrator) startReviewChecks(taskID string, gen uint64) {
	ctx, cancel := context.WithTimeout(context.Background(), checkStoreTimeout)
	defer cancel()
	if _, err := o.queueChecks(ctx, taskID, gen, checkSelection{source: model.CheckSourceReview}); err != nil &&
		!errors.Is(err, errChecksStale) {
		o.log.Warn("checks: queue on review", "task", taskID, "err", err)
	}
}

// queueChecks snapshots the selected definitions into queued rows and starts
// the batch. It returns no rows (and no error) for a review settle when the
// project has no run_on_review checks.
func (o *Orchestrator) queueChecks(ctx context.Context, taskID string, gen uint64, sel checkSelection) ([]model.CheckRun, error) {
	task, err := o.st.GetTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	if task == nil {
		return nil, fmt.Errorf("%w: task %s", ErrNotFound, taskID)
	}
	defs, err := o.selectChecks(ctx, *task, sel)
	if err != nil || len(defs) == 0 {
		return nil, err
	}
	if task.RunnerID != "" {
		// A check runs in the task's working directory, which is on the
		// runner, so it runs there. A runner that is away, or too old to
		// run one, refuses a manual run and skips a review's, on record.
		if _, err := o.reviewRunner(task.RunnerID, "running checks"); err != nil {
			if sel.source == model.CheckSourceManual {
				return nil, err
			}
			reason := "runner_unsupported"
			var offline *RunnerOfflineError
			if errors.As(err, &offline) {
				reason = "runner_offline"
			}
			o.timeline(ctx, taskID, "", "checks.skipped", map[string]any{
				"runner": task.RunnerID, "reason": reason, "checks": len(defs), "message": err.Error(),
			})
			return nil, nil
		}
	}
	run, err := o.st.LatestRun(ctx, taskID)
	if err != nil {
		return nil, err
	}
	dir, runID := task.RepoPath, ""
	if run != nil {
		dir, runID = workspaceCwd(*task, *run), run.ID
	}
	bctx, batch, ok := o.checks.register(taskID, gen)
	if !ok {
		return nil, errChecksStale
	}
	rows := make([]model.CheckRun, 0, len(defs))
	timeouts := make([]time.Duration, 0, len(defs))
	for _, d := range defs {
		rows = append(rows, model.CheckRun{
			TaskID: taskID, RunID: runID, CheckID: d.ID, Name: d.Name,
			Command: d.Command, Dir: dir, Source: sel.source, Status: model.CheckQueued,
			ActionID: sel.action,
		})
		timeouts = append(timeouts, time.Duration(d.TimeoutSeconds)*time.Second)
	}
	// The batch is registered first so a cancel that lands while the rows are
	// written still reaches them: the goroutine marks them cancelled.
	wctx, wcancel := context.WithTimeout(context.WithoutCancel(ctx), checkStoreTimeout)
	queued, err := o.st.QueueCheckRuns(wctx, rows)
	wcancel()
	if err != nil {
		o.checks.release(taskID, batch)
		return nil, err
	}
	o.publish(events.CheckUpdated, taskID, runID, 0)
	go o.runCheckBatch(bctx, batch, taskID, task.RunnerID, queued, timeouts)
	return queued, nil
}

// selectChecks returns the definitions a batch runs, in run order.
func (o *Orchestrator) selectChecks(ctx context.Context, task model.Task, sel checkSelection) ([]model.Check, error) {
	if task.ProjectID == "" {
		if sel.source == model.CheckSourceManual {
			return nil, fmt.Errorf("%w: task %s belongs to no project, so it has no checks", ErrInvalid, task.ID)
		}
		return nil, nil
	}
	if sel.checkID != "" {
		c, err := o.GetCheck(ctx, sel.checkID)
		if err != nil {
			return nil, err
		}
		if c.ProjectID != task.ProjectID {
			return nil, fmt.Errorf("%w: check %s", ErrNotFound, sel.checkID)
		}
		if sel.enabledOnly && !c.Enabled {
			return nil, conflict("the check %q is switched off", c.Name)
		}
		return []model.Check{*c}, nil
	}
	defs, err := o.st.ListChecks(ctx, store.CheckFilter{ProjectID: task.ProjectID, EnabledOnly: true})
	if err != nil {
		return nil, err
	}
	if sel.source == model.CheckSourceReview {
		out := defs[:0]
		for _, d := range defs {
			if d.RunOnReview {
				out = append(out, d)
			}
		}
		return out, nil
	}
	if len(defs) == 0 {
		return nil, fmt.Errorf("%w: the project has no enabled checks", ErrInvalid)
	}
	return defs, nil
}

// runCheckBatch executes a task's queued checks one after another once a
// slot of its machine (runnerID, "" for this one) is free. Whatever is left
// when the batch is cancelled is recorded as cancelled (or interrupted at
// shutdown).
func (o *Orchestrator) runCheckBatch(ctx context.Context, batch *checkBatch, taskID, runnerID string, rows []model.CheckRun, timeouts []time.Duration) {
	defer o.checks.release(taskID, batch)
	slots := o.checks.slotsFor(runnerID)
	select {
	case slots <- struct{}{}:
		defer func() { <-slots }()
	case <-ctx.Done():
		o.cancelQueuedChecks(taskID, rows, context.Cause(ctx))
		return
	}
	for i := range rows {
		if ctx.Err() != nil {
			o.cancelQueuedChecks(taskID, rows[i:], context.Cause(ctx))
			return
		}
		o.executeCheck(ctx, taskID, runnerID, rows[i], timeouts[i])
	}
}

// executeCheck runs one queued check and records its result.
func (o *Orchestrator) executeCheck(ctx context.Context, taskID, runnerID string, row model.CheckRun, timeout time.Duration) {
	started := time.Now().UTC()
	sctx, cancel := context.WithTimeout(context.Background(), checkStoreTimeout)
	ok, err := o.st.StartCheckRun(sctx, row.ID, started)
	cancel()
	if err != nil {
		o.log.Warn("checks: mark running", "task", taskID, "check", row.Name, "err", err)
		return
	}
	if !ok {
		return // already finished (interrupted or cancelled elsewhere)
	}
	row.Status = model.CheckRunning
	row.StartedAt = &started
	o.publish(events.CheckUpdated, taskID, row.RunID, 0)

	res := o.runCheck(ctx, runnerID, row, timeout)
	row.Status = res.status
	row.ExitCode = res.exitCode
	// The command runs in the task's checkout and may print what the agent
	// could: its output is masked like the conversation. ctx may be the
	// check's cancelled one.
	mctx, mcancel := context.WithTimeout(context.Background(), checkStoreTimeout)
	row.Output = o.maskerForTask(mctx, taskID).Mask(res.output)
	mcancel()
	row.OutputTruncated = res.truncated
	row.Reason = res.reason
	row.DurationMS = res.duration.Milliseconds()
	row.Commit, row.Tree = res.commit, res.tree
	if res.status == model.CheckCancelled {
		row.Status, row.Reason = cancelledCheckState(context.Cause(ctx))
		if res.reason != "" {
			// A check that could not be stopped says so after its cause.
			row.Reason += "; " + res.reason
		}
	}
	o.finishCheck(taskID, row)
}

// cancelledCheckState maps a cancellation cause onto the recorded result: a
// shutdown is an interruption (error), anything else a cancellation.
func cancelledCheckState(cause error) (model.CheckRunStatus, string) {
	if cause == nil {
		return model.CheckCancelled, "cancelled"
	}
	if errors.Is(cause, errChecksShutdown) {
		return model.CheckError, errChecksShutdown.Error()
	}
	return model.CheckCancelled, cause.Error()
}

// cancelQueuedChecks records rows that never started.
func (o *Orchestrator) cancelQueuedChecks(taskID string, rows []model.CheckRun, cause error) {
	status, reason := cancelledCheckState(cause)
	for _, row := range rows {
		row.Status = status
		row.Reason = reason
		o.finishCheck(taskID, row)
	}
}

// finishCheck stores a result, publishes it and writes the timeline. A row
// that already finished (marked interrupted at boot, for example) is left
// alone.
func (o *Orchestrator) finishCheck(taskID string, row model.CheckRun) {
	now := time.Now().UTC()
	row.FinishedAt = &now
	ctx, cancel := context.WithTimeout(context.Background(), checkStoreTimeout)
	defer cancel()
	ok, err := o.st.FinishCheckRun(ctx, row)
	if err != nil {
		o.log.Warn("checks: record result", "task", taskID, "check", row.Name, "err", err)
		return
	}
	if !ok {
		return
	}
	o.publish(events.CheckUpdated, taskID, row.RunID, 0)
	if row.ActionID != "" {
		o.noteAgentTask(taskID) // its thread hears of it
	}
	payload := map[string]any{
		"check": row.CheckID, "check_run": row.ID, "name": row.Name,
		"status": string(row.Status), "duration_ms": row.DurationMS, "source": row.Source,
	}
	if row.ExitCode != nil {
		payload["exit_code"] = *row.ExitCode
	}
	if row.Reason != "" {
		payload["reason"] = row.Reason
	}
	if row.Commit != "" {
		payload["commit"], payload["tree"] = row.Commit, row.Tree
	}
	switch {
	case row.Status == model.CheckPassed:
		o.timeline(ctx, taskID, row.RunID, "check.passed", payload)
	case row.Status.Failing():
		o.timeline(ctx, taskID, row.RunID, "check.failed", payload)
	case row.Status == model.CheckCancelled && row.StartedAt != nil:
		// Only a check that was actually running is worth a timeline row.
		o.timeline(ctx, taskID, row.RunID, "check.cancelled", payload)
	}
}

// interruptCheckRuns marks checks a previous process left queued or running
// as error with reason "interrupted". It runs once at construction, before
// anything can queue new checks.
func (o *Orchestrator) interruptCheckRuns() {
	if o.st == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), checkStoreTimeout)
	defer cancel()
	tasks, err := o.st.InterruptCheckRuns(ctx)
	if err != nil {
		o.log.Warn("checks: mark interrupted runs", "err", err)
		return
	}
	if len(tasks) > 0 {
		o.log.Info("checks: marked interrupted runs", "tasks", len(tasks))
	}
}

// taskChecks returns the latest result per check for a task, in project check
// order (checks that were deleted since come last), plus the number of the
// project's enabled checks.
func (o *Orchestrator) taskChecks(ctx context.Context, task model.Task) ([]model.CheckRun, int, error) {
	latest, err := o.st.LatestCheckRuns(ctx, task.ID)
	if err != nil {
		return nil, 0, err
	}
	if task.ProjectID == "" {
		return latest, 0, nil
	}
	defs, err := o.st.ListChecks(ctx, store.CheckFilter{ProjectID: task.ProjectID})
	if err != nil {
		return nil, 0, err
	}
	order := make(map[string]int, len(defs))
	enabled := 0
	for i, d := range defs {
		order[d.ID] = i
		if d.Enabled {
			enabled++
		}
	}
	rank := func(r model.CheckRun) int {
		if i, ok := order[r.CheckID]; ok {
			return i
		}
		return len(defs)
	}
	// Stable insertion sort: a handful of checks, and ties keep run order.
	for i := 1; i < len(latest); i++ {
		for j := i; j > 0 && rank(latest[j]) < rank(latest[j-1]); j-- {
			latest[j], latest[j-1] = latest[j-1], latest[j]
		}
	}
	return latest, enabled, nil
}

// checksForDone summarises the latest check results for the done timeline
// event, so a completion over a failing or running check is on record.
func (o *Orchestrator) checksForDone(ctx context.Context, taskID string) []map[string]any {
	latest, err := o.st.LatestCheckRuns(ctx, taskID)
	if err != nil || len(latest) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(latest))
	for _, r := range latest {
		out = append(out, map[string]any{"name": r.Name, "status": string(r.Status)})
	}
	return out
}
