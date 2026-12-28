package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/agentproposal"
	"deltaagent.app/delta-agent/internal/events"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/modelcatalog"
	"deltaagent.app/delta-agent/internal/store"
)

// Setting up agents of Agent mode for a project: a person answers a few
// questions, the model proposes agents, the person edits them or asks for a
// change, and approves the ones they want.
//
// The proposal is written by one jailed step without tools, admitted like a
// report job and run on what the built-in Agent's chat runs on for this
// person. Its answer is text that is read forgivingly (agentproposal) and only
// fills in fields a person will see. The project, that the agent is private,
// its id, the account behind a model preference and the most autonomy it can
// get (Manage) are set here, whatever the answer or a file of the repository
// says. The agents are created by CreateThreadAgent, as the person, with every
// check it makes for one they fill in by hand.

const (
	maxSetupGoal    = 4 << 10
	maxSetupRequest = 4 << 10
	maxAgentPurpose = 500
)

// ThreadAgentSetupError is a change the state of a setup refuses. Code is
// setup_busy (a proposal is being written), setup_stale (the proposal is no
// longer the current one), setup_agent_created (it is an agent already) or
// setup_agent_deleted (it was one, and its owner deleted it).
type ThreadAgentSetupError struct{ Code, Message string }

func (e *ThreadAgentSetupError) Error() string { return e.Message }

func setupErr(err error) error {
	switch {
	case errors.Is(err, store.ErrSetupBusy):
		return &ThreadAgentSetupError{"setup_busy", "agents are being proposed: wait for it or stop it"}
	case errors.Is(err, store.ErrSetupStale):
		return &ThreadAgentSetupError{"setup_stale", "this proposal is replaced by a newer one: reload it"}
	case errors.Is(err, store.ErrSetupMade):
		return &ThreadAgentSetupError{"setup_agent_created", "this agent is already created: change it in its own settings"}
	case errors.Is(err, store.ErrSetupAgentGone):
		return &ThreadAgentSetupError{"setup_agent_deleted", "this agent was created and deleted since; it is not created again"}
	}
	return err
}

// liveSetup is a proposal being written.
type liveSetup struct {
	owner, project, jobID string
	cancel                context.CancelFunc
	stopped               bool
	done                  chan struct{}
}

func setupKey(owner, project string) string { return owner + "\x00" + project }

// readableSetupProject is the project of a setup for someone who can open it now.
// Losing it takes the whole setup out of reach and keeps it stored.
func (o *Orchestrator) readableSetupProject(ctx context.Context, project string, reader SourceReader) (*model.Project, error) {
	if !reader.reaches(project) {
		return nil, fmt.Errorf("%w: %s", ErrLinkNotFound, project)
	}
	p, err := o.getProject(ctx, project)
	if errors.Is(err, ErrNotFound) {
		return nil, fmt.Errorf("%w: %s", ErrLinkNotFound, project)
	}
	return p, err
}

// openSetupProject is readableSetupProject for a change: an archived project gets no
// agents.
func (o *Orchestrator) openSetupProject(ctx context.Context, project string, reader SourceReader) (*model.Project, error) {
	if err := o.checkNewLinks(ctx, []string{project}, reader); err != nil {
		return nil, err
	}
	return o.readableSetupProject(ctx, project, reader)
}

// ThreadAgentSetup is what the person has for a project: an empty setup
// before they answered anything.
func (o *Orchestrator) ThreadAgentSetup(ctx context.Context, owner, project string, reader SourceReader) (*model.ThreadAgentSetup, error) {
	p, err := o.readableSetupProject(ctx, project, reader)
	if err != nil {
		return nil, err
	}
	v, err := o.st.ThreadAgentSetup(ctx, owner, project)
	if errors.Is(err, store.ErrNotFound) {
		v, err = &model.ThreadAgentSetup{ProjectID: project}, nil
	}
	if err != nil {
		return nil, err
	}
	return v, o.describeSetup(ctx, owner, p, v)
}

// describeSetup fills what is read each time: whether the repository can be
// read, and which agents of the proposal exist by now.
func (o *Orchestrator) describeSetup(ctx context.Context, owner string, p *model.Project, v *model.ThreadAgentSetup) error {
	v.ScanOffered = scanOffered(ctx, p)
	if v.Files == nil {
		v.Files = []model.ThreadAgentSetupFile{}
	}
	if v.Agents == nil {
		v.Agents = []model.ProposedAgent{}
	}
	if v.Made == nil {
		v.Made = []model.MadeAgent{}
	}
	state := map[string]string{}
	if len(v.Made) > 0 {
		agents, err := o.st.ListThreadAgents(ctx, owner)
		if err != nil {
			return err
		}
		for i := range v.Made {
			m := &v.Made[i]
			m.Deleted = !slices.ContainsFunc(agents, func(a model.ThreadAgent) bool { return a.ID == m.ID })
			state[m.ID] = model.ProposedAgentCreated
			if m.Deleted {
				state[m.ID] = model.ProposedAgentDeleted
			}
		}
	}
	for i := range v.Agents {
		a := &v.Agents[i]
		if a.State = state[a.ID]; a.State == "" {
			a.State = model.ProposedAgentOpen
		}
	}
	return nil
}

// ThreadAgentSetupPatch is PATCH /api/thread-agent-setups/{project}: the
// answers, whether the repository may be read, or an edit of one proposed
// agent in the proposal Revision.
type ThreadAgentSetupPatch struct {
	Answers  *model.ThreadAgentSetupAnswers `json:"answers"`
	Scan     *bool                          `json:"scan"`
	Revision int                            `json:"revision"`
	Agent    *ProposedAgentEdit             `json:"agent"`
}

// ProposedAgentEdit is a proposed agent as the person wants it. Autonomy may
// be Autopilot here: a person chose it.
type ProposedAgentEdit struct {
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	Purpose      string         `json:"purpose"`
	Instructions string         `json:"instructions"`
	Autonomy     model.Autonomy `json:"autonomy"`
	// Limits stay as they are when absent.
	Limits *model.AgentLimits `json:"limits"`
	Choice model.ChatChoice   `json:"choice"`
}

func checkSetupAnswers(a *model.ThreadAgentSetupAnswers) error {
	a.Goal = strings.TrimSpace(a.Goal)
	if len(a.Goal) > maxSetupGoal {
		return fmt.Errorf("%w: goal holds at most %d KiB", ErrInvalid, maxSetupGoal>>10)
	}
	for _, q := range []struct {
		name, answer string
		allowed      []string
	}{
		{"work", a.Work, model.ThreadAgentSetupWork},
		{"stage", a.Stage, model.ThreadAgentSetupStages},
		{"style", a.Style, model.ThreadAgentSetupStyles},
		{"autonomy", string(a.Autonomy), []string{string(model.AutonomyAsk), string(model.AutonomyManage)}},
	} {
		if q.answer != "" && !slices.Contains(q.allowed, q.answer) {
			return fmt.Errorf("%w: %s is empty or one of %s", ErrInvalid, q.name, strings.Join(q.allowed, ", "))
		}
	}
	return nil
}

// setupAgentInput is a proposed agent as CreateThreadAgent takes it. The
// purpose is the first thing the agent reads of its instructions.
func setupAgentInput(project string, a model.ProposedAgent) ThreadAgentInput {
	instructions := strings.TrimSpace(a.Purpose + "\n\n" + a.Instructions)
	return ThreadAgentInput{Name: a.Name, Instructions: instructions, ProjectIDs: []string{project},
		Autonomy: &a.Autonomy, Limits: &a.Limits, Choice: &a.Choice, proposed: &a}
}

// UpdateThreadAgentSetup saves answers or an edit. Nothing changes while a
// proposal is being written.
func (o *Orchestrator) UpdateThreadAgentSetup(ctx context.Context, owner, project string, in ThreadAgentSetupPatch, reader SourceReader) (*model.ThreadAgentSetup, error) {
	if (in.Answers == nil && in.Scan == nil) == (in.Agent == nil) {
		return nil, fmt.Errorf("%w: specify answers and scan, or agent", ErrInvalid)
	}
	p, err := o.openSetupProject(ctx, project, reader)
	if err != nil {
		return nil, err
	}
	patch := store.ThreadAgentSetupPatch{Answers: in.Answers, Scan: in.Scan, Revision: in.Revision}
	if in.Answers != nil {
		if err := checkSetupAnswers(in.Answers); err != nil {
			return nil, err
		}
	}
	if in.Agent != nil {
		if patch.Agent, err = o.editedAgent(ctx, owner, project, in); err != nil {
			return nil, setupErr(err)
		}
	}
	v, err := o.st.UpdateThreadAgentSetup(ctx, owner, project, patch)
	if err != nil {
		return nil, setupErr(err)
	}
	if in.Agent != nil {
		o.setupChanged(owner)
	}
	return v, o.describeSetup(ctx, owner, p, v)
}

// editedAgent is the proposed agent with the person's edit in it, checked as
// CreateThreadAgent will check it. The model is checked when it changed, so
// that a choice that went stale does not hold back another edit.
func (o *Orchestrator) editedAgent(ctx context.Context, owner, project string, in ThreadAgentSetupPatch) (*model.ProposedAgent, error) {
	current, err := o.st.ThreadAgentSetup(ctx, owner, project)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			err = store.ErrSetupStale
		}
		return nil, err
	}
	i := slices.IndexFunc(current.Agents, func(a model.ProposedAgent) bool { return a.ID == in.Agent.ID })
	if i < 0 || current.Revision != in.Revision {
		return nil, store.ErrSetupStale
	}
	a := current.Agents[i]
	if in.Agent.Choice != a.Choice {
		if err := o.checkAgentChoice(ctx, owner, "", &in.Agent.Choice); err != nil {
			return nil, err
		}
		a.Choice, a.DroppedModel, a.DroppedReason = in.Agent.Choice, "", ""
	}
	a.Name, a.Autonomy = strings.Join(strings.Fields(in.Agent.Name), " "), in.Agent.Autonomy
	a.Purpose, a.Instructions = strings.Join(strings.Fields(in.Agent.Purpose), " "), strings.TrimSpace(in.Agent.Instructions)
	if len([]rune(a.Purpose)) > maxAgentPurpose {
		return nil, fmt.Errorf("%w: purpose holds at most %d characters", ErrInvalid, maxAgentPurpose)
	}
	if in.Agent.Limits != nil {
		a.Limits = *in.Agent.Limits
	}
	made := setupAgentInput(project, a)
	fields := ThreadAgentPatch{Name: &made.Name, Instructions: &made.Instructions, Autonomy: made.Autonomy, Limits: made.Limits}
	return &a, fields.check()
}

// setupChanged tells the owner's open tabs to read again.
func (o *Orchestrator) setupChanged(owner string) {
	o.bus.Publish(events.Event{Type: events.ThreadUpdated, ThreadOwner: owner})
}

// builtinRunFor settles what a proposal runs on: what a new thread with the
// built-in Agent would run on for this person.
func (o *Orchestrator) builtinRunFor(ctx context.Context, owner string) chatPick {
	run, err := func() (*chatRun, error) {
		def, err := o.agentDefault(ctx, owner, "")
		if err != nil {
			return nil, err
		}
		place, err := o.chatPlaceOf(ctx, owner, "")
		if err != nil {
			return nil, err
		}
		return o.resolveDefault(ctx, place, def)
	}()
	return chatPick{run: run, err: err}
}

// ThreadAgentSetupJobInput is POST /api/thread-agent-setups/{project}/job:
// propose agents from the answers, or change the proposal Revision as Request
// says. A repeat with the same ClientID starts nothing.
type ThreadAgentSetupJobInput struct {
	ClientID string `json:"client_id"`
	Request  string `json:"request"`
	Revision int    `json:"revision"`
}

// StartThreadAgentSetup starts writing a proposal. It holds a concurrency
// slot like a turn and honours a pause, the project's too; started is false for a repeat.
func (o *Orchestrator) StartThreadAgentSetup(ctx context.Context, owner, project string, in ThreadAgentSetupJobInput, reader SourceReader) (v *model.ThreadAgentSetup, started bool, err error) {
	in.Request = strings.TrimSpace(in.Request)
	switch {
	case strings.TrimSpace(in.ClientID) == "" || len(in.ClientID) > 128:
		return nil, false, fmt.Errorf("%w: client_id (1 to 128 bytes) required", ErrInvalid)
	case len(in.Request) > maxSetupRequest:
		return nil, false, fmt.Errorf("%w: request holds at most %d KiB", ErrInvalid, maxSetupRequest>>10)
	case in.Revision < 0 || in.Request != "" && in.Revision == 0:
		return nil, false, fmt.Errorf("%w: a change starts from a proposal (revision)", ErrInvalid)
	}
	p, err := o.openSetupProject(ctx, project, reader)
	if err != nil {
		return nil, false, err
	}
	pick := o.builtinRunFor(ctx, owner) // before the admission lock, as a turn
	if v, started, err = o.startSetup(ctx, owner, project, in, pick); err != nil {
		return nil, false, setupErr(err)
	}
	return v, started, o.describeSetup(ctx, owner, p, v)
}

func (o *Orchestrator) startSetup(ctx context.Context, owner, project string, in ThreadAgentSetupJobInput, pick chatPick) (*model.ThreadAgentSetup, bool, error) {
	t := &o.turns
	t.mu.Lock()
	defer t.mu.Unlock()
	// A transport retry is a read, even during a pause or at capacity.
	if repeat, err := o.st.ThreadAgentSetupRepeat(ctx, owner, project, in.ClientID); err != nil {
		return nil, false, err
	} else if repeat {
		v, err := o.st.ThreadAgentSetup(ctx, owner, project)
		return v, false, err
	}
	key := setupKey(owner, project)
	if t.setups[key] != nil {
		return nil, false, store.ErrSetupBusy
	}
	if err := o.reserveTurnFor(ctx, pick, project); err != nil {
		return nil, false, err
	}
	jobID := newID("job_")
	v, started, err := o.st.StartThreadAgentSetup(ctx, owner, project, store.ThreadAgentSetupStart{
		ClientID: in.ClientID, JobID: jobID, Request: in.Request, Revision: in.Revision,
	})
	if err != nil || !started {
		o.releaseTurn()
		return v, false, err
	}
	step := context.WithValue(context.WithValue(o.schedCtx, chatRunKey{}, pick.run), chatStepKey{}, setupStep)
	runCtx, cancel := context.WithTimeout(step, pick.run.timeout())
	j := &liveSetup{owner: owner, project: project, jobID: jobID, cancel: cancel, done: make(chan struct{})}
	t.setups[key] = j
	o.setupChanged(owner)
	// The job has lists of its own: describeSetup writes into those of the answer.
	from := *v
	from.Agents, from.Made = slices.Clone(v.Agents), slices.Clone(v.Made)
	t.wg.Go(func() { o.executeSetup(runCtx, j, from, pick.run) })
	return v, true, nil
}

// executeSetup writes the proposal and settles the job.
func (o *Orchestrator) executeSetup(ctx context.Context, j *liveSetup, from model.ThreadAgentSetup, run *chatRun) {
	defer j.cancel()
	var res store.ThreadAgentSetupResult
	var reply string
	var usage *model.Usage
	started := time.Now()
	err := o.checkChatBudget(ctx, run, false)
	if err == nil {
		var input []turnText
		if input, err = o.setupInput(ctx, j.owner, from, run, &res); err == nil {
			reply, usage, err = o.turns.run(ctx, input, func(string) {})
		}
	}
	o.recordChatSpend(run, started, usage, false)
	if errors.Is(err, errSetupScan) {
		res.Failure = errSetupScan.Error()
	} else {
		res.Failure = stepFailure(ctx.Err(), reply, err)
	}
	if res.Failure == "" {
		res.Summary, res.Agents, res.Failure = o.readSetup(ctx, j.owner, from, run, reply)
	}
	res.JobID, res.Run = j.jobID, run.record()

	o.turns.mu.Lock()
	defer o.turns.mu.Unlock()
	defer close(j.done)
	defer delete(o.turns.setups, setupKey(j.owner, j.project))
	defer o.releaseTurn()
	res.Cancelled = j.stopped
	save, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	changed, err := o.st.SettleThreadAgentSetup(save, j.owner, j.project, res)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		o.log.Error("settle proposed agents", "err", err)
	}
	if changed {
		o.setupChanged(j.owner)
	}
}

// readSetup turns the model's answer into agents this person can approve, or
// says why it holds none: unreadable, or nothing_new when it only names
// agents that are there already.
func (o *Orchestrator) readSetup(ctx context.Context, owner string, from model.ThreadAgentSetup, run *chatRun, reply string) (string, []model.ProposedAgent, string) {
	p, ok := agentproposal.Parse(reply)
	if !ok {
		return "", nil, "unreadable"
	}
	there, err := o.setupAgentsThere(ctx, owner, from)
	if err != nil {
		o.log.Error("read the agents of a project", "err", err)
		return "", nil, "provider_failed"
	}
	var out []model.ProposedAgent
	for _, a := range p.Agents {
		if slices.ContainsFunc(there, func(t setupAgentThere) bool { return agentproposal.Key(t.Name) == agentproposal.Key(a.Name) }) {
			continue
		}
		agent := model.ProposedAgent{ID: newID("tag_"), Name: a.Name, Purpose: a.Purpose, Instructions: a.Instructions,
			Reason: a.Reason, Autonomy: model.AutonomyManage}
		if a.Ask || from.Answers.Autonomy == model.AutonomyAsk {
			agent.Autonomy = model.AutonomyAsk
		}
		if kept, ok := keptChoice(from, a, run); ok {
			agent.Choice = kept
		} else if a.Family != "" {
			agent.Choice, agent.DroppedReason = o.setupChoice(ctx, owner, run, a)
			if agent.DroppedReason != "" {
				agent.DroppedModel = modelcatalog.FamilyLabel(run.familyPrefix() + a.Family)
			}
		}
		out = append(out, agent)
	}
	if len(out) == 0 {
		return "", nil, "nothing_new"
	}
	return p.Summary, out, ""
}

// keptChoice is what the proposal that is being changed had for a, when the
// model repeats it and only the person can have chosen it: a model of another
// agent CLI than the one that writes the proposal.
func keptChoice(from model.ThreadAgentSetup, a agentproposal.Agent, run *chatRun) (model.ChatChoice, bool) {
	for _, was := range from.Agents {
		c, ok := modelcatalog.ParseChoice(was.Choice.Model)
		if ok && was.Choice.Kind != run.kind() && agentproposal.Key(was.Name) == agentproposal.Key(a.Name) && setupFamily(c) == a.Family {
			return was.Choice, true
		}
	}
	return model.ChatChoice{}, false
}

// setupChoice is a proposed family as a choice this person could save: its
// newest version on the account the proposal ran on. It is no preference,
// with the reason, when that costs money per turn, when the person blocked
// it, or when the account does not have it: those are for the person to pick.
func (o *Orchestrator) setupChoice(ctx context.Context, owner string, run *chatRun, a agentproposal.Agent) (model.ChatChoice, string) {
	if pays, err := o.paysPerTurn(ctx, run.kind(), run.account.ID); err != nil || pays {
		return model.ChatChoice{}, model.DroppedPerTurn
	}
	c := model.ChatChoice{Kind: run.ran.Kind, Account: run.account.ID, Model: modelcatalog.Choice{Family: run.familyPrefix() + a.Family}.String()}
	if slices.Contains(claudeEfforts, a.Effort) {
		c.Effort = a.Effort
	}
	err := o.checkAgentChoice(ctx, owner, "", &c)
	var blocked *PreferenceError
	switch {
	case err == nil:
		return c, ""
	case errors.As(err, &blocked):
		return model.ChatChoice{}, model.DroppedBlocked
	}
	return model.ChatChoice{}, model.DroppedUnavailable
}

// StopThreadAgentSetup stops the proposal being written, or takes the notice
// of one that ended without a proposal away. The proposal before it stays.
func (o *Orchestrator) StopThreadAgentSetup(ctx context.Context, owner, project string, reader SourceReader) (*model.ThreadAgentSetup, error) {
	if _, err := o.readableSetupProject(ctx, project, reader); err != nil {
		return nil, err
	}
	t := &o.turns
	running, err := o.stopSetup(ctx, owner, project)
	if err != nil {
		return nil, err
	}
	if !running {
		// Under the lock a pending job without a worker is one a store error
		// orphaned: a job that starts registers its worker under the lock.
		t.mu.Lock()
		var changed bool
		if t.setups[setupKey(owner, project)] == nil {
			changed, err = o.st.ClearThreadAgentSetupJob(ctx, owner, project)
		}
		t.mu.Unlock()
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return nil, err
		}
		if changed {
			o.setupChanged(owner)
		}
	}
	return o.ThreadAgentSetup(ctx, owner, project, reader)
}

// stopSetup stops a job and waits until it settled; false when none runs.
func (o *Orchestrator) stopSetup(ctx context.Context, owner, project string) (bool, error) {
	o.turns.mu.Lock()
	j := o.turns.setups[setupKey(owner, project)]
	if j != nil {
		j.stopped = true
		j.cancel()
	}
	o.turns.mu.Unlock()
	if j == nil {
		return false, nil
	}
	select {
	case <-ctx.Done():
		return true, ctx.Err()
	case <-j.done:
		return true, nil
	}
}

// DeleteThreadAgentSetup starts the person over: their answers, the proposal
// and the changes they asked for are erased. The agents they made stay.
func (o *Orchestrator) DeleteThreadAgentSetup(ctx context.Context, owner, project string, reader SourceReader) error {
	if _, err := o.readableSetupProject(ctx, project, reader); err != nil {
		return err
	}
	if _, err := o.stopSetup(ctx, owner, project); err != nil {
		return err
	}
	if err := o.st.DeleteThreadAgentSetup(ctx, owner, project); err != nil {
		return err
	}
	o.setupChanged(owner)
	return nil
}

// ThreadAgentSetupOutcome is what became of one approved agent: the agent,
// whether this request created it, or why there is none.
type ThreadAgentSetupOutcome struct {
	ID      string
	Agent   *model.ThreadAgent
	Created bool
	Err     error
}

// ApproveThreadAgentSetup creates the proposed agents with these ids, as the
// person: private, and linked to this project alone. Each has its own
// outcome, so one that fails holds none back, and one that was created before
// is returned as it is now.
func (o *Orchestrator) ApproveThreadAgentSetup(ctx context.Context, owner, project string, ids []string, reader SourceReader) ([]ThreadAgentSetupOutcome, error) {
	if len(ids) == 0 || len(ids) > agentproposal.MaxAgents {
		return nil, fmt.Errorf("%w: approve 1 to %d agents", ErrInvalid, agentproposal.MaxAgents)
	}
	if _, err := o.openSetupProject(ctx, project, reader); err != nil {
		return nil, err
	}
	v, err := o.st.ThreadAgentSetup(ctx, owner, project)
	if errors.Is(err, store.ErrNotFound) {
		return nil, setupErr(store.ErrSetupStale)
	}
	if err != nil {
		return nil, err
	}
	var out []ThreadAgentSetupOutcome
	for _, id := range ids {
		if slices.ContainsFunc(out, func(done ThreadAgentSetupOutcome) bool { return done.ID == id }) {
			continue
		}
		res := ThreadAgentSetupOutcome{ID: id}
		res.Agent, res.Created, res.Err = o.approveAgent(ctx, owner, project, v, id, reader)
		out = append(out, res)
	}
	return out, nil
}

func (o *Orchestrator) approveAgent(ctx context.Context, owner, project string, v *model.ThreadAgentSetup, id string, reader SourceReader) (*model.ThreadAgent, bool, error) {
	if slices.ContainsFunc(v.Made, func(m model.MadeAgent) bool { return m.ID == id }) {
		a, err := o.st.GetThreadAgent(ctx, owner, id)
		if errors.Is(err, store.ErrNotFound) {
			return nil, false, setupErr(store.ErrSetupAgentGone)
		}
		if err != nil {
			return nil, false, err
		}
		return a, false, o.describeThreadAgent(ctx, a, reader)
	}
	i := slices.IndexFunc(v.Agents, func(a model.ProposedAgent) bool { return a.ID == id })
	if i < 0 {
		return nil, false, setupErr(store.ErrSetupStale)
	}
	in := setupAgentInput(project, v.Agents[i])
	created := false
	in.created = &created
	a, err := o.CreateThreadAgent(ctx, owner, in, reader)
	return a, created, setupErr(err)
}

// cancelThreadAgentSetups stops the proposals being written for a project
// that is deleted: their rows went with it.
func (o *Orchestrator) cancelThreadAgentSetups(project string) {
	o.turns.mu.Lock()
	defer o.turns.mu.Unlock()
	for _, j := range o.turns.setups {
		if j.project == project {
			j.stopped = true
			j.cancel()
		}
	}
}

// interruptThreadAgentSetups fails the proposals a previous process left
// pending: their answer is unknown and they are never replayed.
func (o *Orchestrator) interruptThreadAgentSetups(ctx context.Context) {
	pending, err := o.st.PendingThreadAgentSetups(ctx)
	if err != nil {
		o.log.Error("read interrupted agent proposals", "err", err)
		return
	}
	for _, p := range pending {
		if _, err := o.st.SettleThreadAgentSetup(ctx, p.Owner, p.Project, store.ThreadAgentSetupResult{JobID: p.JobID, Failure: "interrupted"}); err != nil {
			o.log.Error("interrupt an agent proposal", "err", err)
		}
	}
}
