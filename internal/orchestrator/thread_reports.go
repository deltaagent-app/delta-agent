package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/store"
)

// Reports: a private write-up its owner makes from an Agent
// thread. A report belongs to the thread and dies with it; it never
// reaches a project, the artifact list, a task or a search index. Writing
// one is an isolated model call like a turn, with the same sandbox, system
// prompt and concurrency slot, and the report instruction as its last user
// message: it creates no task and starts no agent. Every save is a new
// revision; nothing rewrites one.
const (
	MaxThreadReports     = 20
	maxReportRevisions   = 200
	maxReportBytes       = 64 << 10
	maxReportInstruction = 4 << 10
	// maxReportWork bounds the Work sources records a basis keeps.
	maxReportWork = 8
)

// reportInstruction asks for a generation.
const reportInstruction = `Write a report of this conversation for me to keep, review and share. ` + reportFormat

// reportFormat is the shape of a generation. The headings are what
// parseReport reads; it forgives other shapes.
const reportFormat = `Use only what the conversation, any attached files, any Work sources and any web pages hold, and never invent a figure. Answer in Markdown: start with a level-1 heading giving the report a short title, then exactly these five sections, each under a level-2 heading with this name, in this order:

## Summary
Three to five sentences: what was asked and what was found.

## Evidence
The findings behind the summary, as a bulleted list. Keep every citation exactly as the conversation gives it, such as [file: NAME, rows N-M], [ABC-12] or [task:tsk_ab12cd]. Say when a finding rests on the conversation alone. When evidence for a claim is missing, write "Missing evidence:" and what would settle it.

## Tables
The figures that help as Markdown tables, with units and the date range each covers. Write "No tables." when none help.

## Uncertainties
What is unclear, assumed or missing; the time ranges the figures cover, with their timezone; and every source that was unavailable, truncated, partial or left out.

## Recommended actions
A numbered list. Start each item with a short bold title, then one sentence of context, then a nested bullet starting "Done when:" that says how to tell the work is finished. Write "No actions." when none follow.

Add no other sections, no preamble and no closing remark.`

// refineInstruction asks for one section again: %s is its name, then the
// report and the person's request follow.
const refineInstruction = `Rewrite only the "%s" section of the report below, as my request says. Use only what the conversation, any attached files and any Work sources hold, and never invent a figure. Keep the citations that still apply exactly as written. Keep the section's form: a numbered list with bold titles and "Done when:" bullets for Recommended actions, Markdown tables for Tables. Answer with the section's new Markdown text only, without its heading, the other sections, a preamble or a closing remark.`

type liveReport struct {
	owner, thread, report, jobID string
	cancel                       context.CancelFunc
	stopped                      bool
	draft                        string
	done                         chan struct{}
}

// ReportError is a report change the report's state refuses. Code is
// reports_full, revisions_full, report_busy (a job runs) or report_stale
// (a newer revision exists).
type ReportError struct{ Code, Message string }

func (e *ReportError) Error() string { return e.Message }

func reportErr(err error) error {
	switch {
	case errors.Is(err, store.ErrReportsFull):
		return &ReportError{"reports_full", fmt.Sprintf("a thread holds at most %d reports: delete one first", MaxThreadReports)}
	case errors.Is(err, store.ErrRevisionsFull):
		return &ReportError{"revisions_full", fmt.Sprintf("a report holds at most %d revisions: create a new report", maxReportRevisions)}
	case errors.Is(err, store.ErrReportBusy):
		return &ReportError{"report_busy", "the report is being written: wait for it or stop it"}
	case errors.Is(err, store.ErrReportStale):
		return &ReportError{"report_stale", "the report has a newer revision: reload it and try again"}
	case errors.Is(err, store.ErrReportTooLong):
		return fmt.Errorf("%w: a report holds at most %d KiB", ErrInvalid, maxReportBytes>>10)
	}
	return err
}

func validSection(key string) bool { return slices.Contains(model.ReportSectionKeys, key) }

// ListReports returns the owner's reports of a thread, newest first.
func (o *Orchestrator) ListReports(ctx context.Context, owner, id string) ([]model.AgentReport, error) {
	return o.st.ListReports(ctx, owner, id)
}

// GetReport returns one of the owner's reports with a revision (the
// latest for 0), the draft of a job running on it, and its Work sources
// re-checked for the reader as the thread's turns are.
func (o *Orchestrator) GetReport(ctx context.Context, owner, id, reportID string, revision int) (*model.AgentReportView, error) {
	if revision < 0 {
		return nil, fmt.Errorf("%w: revision is a positive number", ErrInvalid)
	}
	v, err := o.st.GetReport(ctx, owner, id, reportID, revision)
	if err != nil {
		return nil, err
	}
	if v.Job != nil && v.Job.State == "pending" {
		o.turns.mu.Lock()
		if j := o.turns.reports[reportID]; j != nil && j.owner == owner && j.thread == id {
			v.Job.Draft = j.draft
		}
		o.turns.mu.Unlock()
	}
	if v.Revision != nil && len(v.Revision.Basis.Work) > 0 {
		check, err := o.sourceAccess(ctx, sourceReaderFrom(ctx))
		if err != nil {
			return nil, err
		}
		for _, rec := range v.Revision.Basis.Work {
			check.record(rec)
		}
	}
	return v, nil
}

// reportRead is what a job reads: the model input and its basis.
type reportRead struct {
	input []turnText
	basis model.ReportBasis
}

// readForReport assembles a job's input as a turn's: the conversation's
// newest complete pairs, then Work sources assembled now, then the files,
// then the instruction. Nothing is recorded per turn: the basis holds it.
func (o *Orchestrator) readForReport(ctx context.Context, owner string, v *model.AgentThreadView, sources *preparedSources, instruction string) (reportRead, error) {
	var read reportRead
	start := keptFrom(v.Messages)
	for i := range v.Messages {
		if !answered(v.Messages, i) {
			continue
		}
		if i < start {
			read.basis.Omitted++
			continue
		}
		read.basis.Turns++
		if read.basis.From == nil {
			from := v.Messages[i-1].CreatedAt
			read.basis.From = &from
		}
		to := v.Messages[i].CreatedAt
		read.basis.To = &to
	}
	if read.basis.Turns == 0 {
		return read, conflict("the thread has no answered question to report on yet")
	}
	turns, err := o.st.TurnSources(ctx, owner, v.ID)
	if err != nil {
		return read, err
	}
	for i, m := range v.Messages[start:] {
		if rec := turns[m.Seq]; rec != nil && m.Role == "user" && answered(v.Messages, start+i+1) {
			read.basis.Work = append(read.basis.Work, rec)
		}
	}
	read.input = turnInput(v.Messages, instruction)
	if sources != nil {
		last := len(read.input) - 1
		read.input = append(read.input[:last:last], turnText{sourceRole, sources.data}, read.input[last])
		read.basis.Work = append(read.basis.Work, sources.record)
	}
	files, err := o.st.ThreadFileContents(ctx, owner, v.ID)
	if err != nil {
		return read, err
	}
	if len(files) > 0 {
		part, err := turnFilesPartOf(files)
		if err != nil {
			return read, err
		}
		if read.basis.Files, err = basisFiles(part); err != nil {
			return read, err
		}
		read.input = withTurnFiles(read.input, part)
	}
	agent, err := o.threadAgentPart(ctx, owner, v.ID)
	if err != nil {
		return read, err
	}
	last := len(read.input) - 1
	if read.input, read.basis.Notes, err = o.withNotes(ctx, owner, v.ID, read.input, read.input[:last]); err != nil {
		return read, err
	}
	read.input = withThreadAgent(read.input, agent)
	read.basis.Work = newestWork(read.basis.Work)
	return read, nil
}

// basisFiles is what a files part sent of each file.
func basisFiles(part string) ([]model.ReportBasisFile, error) {
	if part == "" {
		return nil, nil
	}
	var sent turnFilesPart
	if err := json.Unmarshal([]byte(part), &sent); err != nil {
		return nil, err
	}
	var out []model.ReportBasisFile
	for _, f := range sent.Files {
		out = append(out, model.ReportBasisFile{Name: f.Name, Kind: f.Kind, Included: f.Included, Truncated: f.Truncated})
	}
	return out, nil
}

// newestWork keeps each record once, oldest first, at most maxReportWork
// of the newest.
func newestWork(recs []*model.TurnSources) []*model.TurnSources {
	seen := map[int64]bool{}
	var out []*model.TurnSources
	for _, r := range recs {
		if r == nil || seen[r.GeneratedAt.UnixNano()] {
			continue
		}
		seen[r.GeneratedAt.UnixNano()] = true
		out = append(out, r)
	}
	slices.SortStableFunc(out, func(a, b *model.TurnSources) int { return a.GeneratedAt.Compare(b.GeneratedAt) })
	return out[max(0, len(out)-maxReportWork):]
}

// CreateReport adds a report to the owner's thread and starts generating
// it. A retry with the same client_id returns that report and false.
func (o *Orchestrator) CreateReport(ctx context.Context, owner, id, clientID string) (*model.AgentReportView, bool, error) {
	if strings.TrimSpace(clientID) == "" || len(clientID) > 128 {
		return nil, false, fmt.Errorf("%w: client_id (1 to 128 bytes) required", ErrInvalid)
	}
	reportID, created, err := o.createReport(ctx, owner, id, clientID)
	if err != nil {
		return nil, false, err
	}
	v, err := o.GetReport(ctx, owner, id, reportID, 0)
	return v, created, err
}

func (o *Orchestrator) createReport(ctx context.Context, owner, id, clientID string) (string, bool, error) {
	pick := o.chatRunFor(ctx, owner, id) // before the admission lock, as a turn
	sources := o.prepareThreadSources(ctx, owner, id)
	t := &o.turns
	t.mu.Lock()
	defer t.mu.Unlock()
	// A transport retry is a read, even during a pause or at capacity.
	if r, err := o.st.ReportByClient(ctx, owner, id, clientID); err == nil {
		return r.ID, false, nil
	} else if !errors.Is(err, store.ErrNotFound) {
		return "", false, err
	}
	v, err := o.st.GetThread(ctx, owner, id)
	if err != nil {
		return "", false, err
	}
	if v.Archived {
		return "", false, conflict("%s", store.ErrThreadConflict)
	}
	read, err := o.readForReport(ctx, owner, v, sources, reportInstruction)
	if err != nil {
		return "", false, err
	}
	if err := o.reserveTurn(ctx, pick); err != nil {
		return "", false, err
	}
	jobID := newID("job_")
	r, created, err := o.st.CreateReport(ctx, owner, id, store.NewReport{ClientID: clientID, Title: v.Title, JobID: jobID, Limit: MaxThreadReports})
	if err != nil || !created {
		o.releaseTurn()
		if err != nil {
			return "", false, reportErr(o.threadChanged(owner, id, false, err))
		}
		return r.ID, false, nil
	}
	o.launchReportJob(owner, id, r.ID, jobID, reportPlan{kind: model.ReportJobGenerate, read: read, run: pick.run})
	return r.ID, true, nil
}

// ReportJobInput is POST /api/threads/{id}/reports/{report}/job: generate
// the report again, or refine one section as the instruction asks. Base is
// the revision the person saw; it must still be the latest.
type ReportJobInput struct {
	Kind        string `json:"kind"`
	Section     string `json:"section,omitempty"`
	Instruction string `json:"instruction,omitempty"`
	Base        int    `json:"base"`
}

// StartReportJob starts a generation or a refine on one of the owner's
// reports. It holds a concurrency slot like a turn and honours a pause.
func (o *Orchestrator) StartReportJob(ctx context.Context, owner, id, reportID string, in ReportJobInput) (*model.AgentReportView, error) {
	in.Instruction = strings.TrimSpace(in.Instruction)
	switch {
	case in.Kind == model.ReportJobGenerate:
		if in.Section != "" || in.Instruction != "" {
			return nil, fmt.Errorf("%w: a generation takes no section or instruction", ErrInvalid)
		}
	case in.Kind == model.ReportJobRefine:
		if !validSection(in.Section) || in.Instruction == "" || len(in.Instruction) > maxReportInstruction {
			return nil, fmt.Errorf("%w: a refine names a section (%s) and an instruction of 1 to %d bytes",
				ErrInvalid, strings.Join(model.ReportSectionKeys, ", "), maxReportInstruction)
		}
		if in.Base < 1 {
			return nil, fmt.Errorf("%w: a refine starts from a revision (base)", ErrInvalid)
		}
	default:
		return nil, fmt.Errorf("%w: kind is generate or refine", ErrInvalid)
	}
	if in.Base < 0 {
		return nil, fmt.Errorf("%w: base is the latest revision's number", ErrInvalid)
	}
	if err := o.startReportJob(ctx, owner, id, reportID, in); err != nil {
		return nil, err
	}
	return o.GetReport(ctx, owner, id, reportID, 0)
}

func (o *Orchestrator) startReportJob(ctx context.Context, owner, id, reportID string, in ReportJobInput) error {
	pick := o.chatRunFor(ctx, owner, id)
	sources := o.prepareThreadSources(ctx, owner, id)
	t := &o.turns
	t.mu.Lock()
	defer t.mu.Unlock()
	v, err := o.st.GetThread(ctx, owner, id)
	if err != nil {
		return err
	}
	current, err := o.st.GetReport(ctx, owner, id, reportID, 0)
	switch {
	case err != nil:
		return err
	case v.Archived:
		return conflict("%s", store.ErrThreadConflict)
	case current.Job != nil && current.Job.State == "pending", t.live[id].writes(reportID):
		return reportErr(store.ErrReportBusy)
	case current.Revisions != in.Base:
		return reportErr(store.ErrReportStale)
	}
	plan := reportPlan{kind: in.Kind, section: in.Section, base: current.Revision, run: pick.run}
	instruction := reportInstruction
	if in.Kind == model.ReportJobRefine {
		instruction = fmt.Sprintf(refineInstruction, reportSectionTitle(in.Section)) +
			"\n\nThe report:\n\n" + reportMarkdown(current.Title, current.Revision.Sections) +
			"\n\nMy request:\n\n" + in.Instruction
	}
	if plan.read, err = o.readForReport(ctx, owner, v, sources, instruction); err != nil {
		return err
	}
	if err := o.reserveTurn(ctx, pick); err != nil {
		return err
	}
	jobID := newID("job_")
	_, err = o.st.StartReportJob(ctx, owner, id, reportID, store.ReportJobStart{
		Kind: in.Kind, Section: in.Section, Instruction: in.Instruction, JobID: jobID, Base: in.Base, Limit: maxReportRevisions,
	})
	if err != nil {
		o.releaseTurn()
		return reportErr(o.threadChanged(owner, id, false, err))
	}
	o.launchReportJob(owner, id, reportID, jobID, plan)
	return nil
}

// reportPlan is what a started job settles with.
type reportPlan struct {
	kind, section string
	// base is the revision a refine rewrites a section of.
	base *model.ReportContent
	read reportRead
	// run is the account, model and effort the job runs on.
	run *chatRun
}

// launchReportJob registers and runs a job the store holds pending. The
// caller holds o.turns.mu and has reserved its slot.
func (o *Orchestrator) launchReportJob(owner, id, reportID, jobID string, plan reportPlan) {
	runCtx, cancel := context.WithTimeout(context.WithValue(o.schedCtx, chatRunKey{}, plan.run), plan.run.timeout())
	j := &liveReport{owner: owner, thread: id, report: reportID, jobID: jobID, cancel: cancel, done: make(chan struct{})}
	o.turns.reports[reportID] = j
	o.threadChanged(owner, id, true, nil)
	o.turns.wg.Go(func() { o.executeReportJob(runCtx, j, plan) })
}

func (o *Orchestrator) executeReportJob(ctx context.Context, j *liveReport, plan reportPlan) {
	defer j.cancel()
	emit := func(draft string) {
		o.turns.mu.Lock()
		defer o.turns.mu.Unlock()
		if ctx.Err() == nil {
			j.draft = draft
			o.threadChanged(j.owner, j.thread, true, nil)
		}
	}
	var reply string
	var usage *model.Usage
	started := time.Now()
	err := o.checkChatBudget(ctx, plan.run, false)
	if err == nil {
		reply, usage, err = o.turns.run(ctx, plan.read.input, emit)
	}
	o.recordChatSpend(plan.run, started, usage, false)
	o.turns.mu.Lock()
	defer o.turns.mu.Unlock()
	defer close(j.done)
	defer delete(o.turns.reports, j.report)
	defer o.releaseTurn()
	res := settleReport(plan, j.stopped, ctx.Err(), reply, err)
	res.JobID, res.Usage, res.Run, res.Limit, res.MaxBytes = j.jobID, usage, plan.run.record(), maxReportRevisions, maxReportBytes
	save, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, changed, err := o.st.SettleReportJob(save, j.owner, j.thread, j.report, res)
	if err = o.threadChanged(j.owner, j.thread, changed, err); err != nil && !errors.Is(err, store.ErrNotFound) {
		o.log.Error("settle Agent report", "err", err)
	}
}

// stepFailure is the turn failure code of a jailed step that writes one text,
// or empty when it wrote one.
func stepFailure(ctxErr error, reply string, err error) string {
	switch {
	case ctxErr != nil || errors.Is(err, context.Canceled):
		return "interrupted"
	case errors.Is(err, errTurnCredentials):
		return errTurnCredentials.Error()
	case errors.Is(err, errTurnDisabled):
		return errTurnDisabled.Error()
	case errors.Is(err, errTurnIsolation):
		return errTurnIsolation.Error()
	case errors.Is(err, errTurnLimit):
		return errTurnLimit.Error()
	case budgetReached(err) != "":
		return budgetReached(err)
	case err != nil || strings.TrimSpace(reply) == "":
		return "provider_failed"
	case len(reply) > maxThreadReply:
		return "too_long"
	}
	return ""
}

// settleReport reads a job's answer into how it ends: stopped, failed with
// a turn's failure code (or unreadable, too_long), or a revision.
func settleReport(plan reportPlan, stopped bool, ctxErr error, reply string, err error) store.ReportJobResult {
	var res store.ReportJobResult
	if stopped {
		res.Cancelled = true
		return res
	}
	if res.Failure = stepFailure(ctxErr, reply, err); res.Failure != "" {
		return res
	}
	res.Basis = plan.read.basis
	if plan.kind == model.ReportJobGenerate {
		title, sections, ok := parseReport(reply)
		if !ok {
			res.Failure = "unreadable"
		}
		res.Title, res.Sections = title, sections
		return res
	}
	body := parseSection(reply, plan.section)
	if body == "" || plan.base == nil {
		res.Failure = "unreadable"
		return res
	}
	res.Sections = slices.Clone(plan.base.Sections)
	found := false
	for i := range res.Sections {
		if res.Sections[i].Key == plan.section {
			res.Sections[i].Body, found = body, true
		}
	}
	if !found {
		res.Sections = append(res.Sections, model.ReportSection{Key: plan.section, Body: body})
	}
	// A refine read the conversation again: the new read, with the Work
	// records the revision it rewrites rested on.
	res.Basis.Work = newestWork(append(slices.Clone(plan.base.Basis.Work), res.Basis.Work...))
	return res
}

// StopReportJob stops the job running on one of the owner's reports, or
// takes a failed job's notice off it. Nothing is saved.
func (o *Orchestrator) StopReportJob(ctx context.Context, owner, id, reportID string) (*model.AgentReportView, error) {
	t := &o.turns
	t.mu.Lock()
	if j := t.reports[reportID]; j != nil && j.owner == owner && j.thread == id {
		j.stopped = true
		j.cancel()
		t.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-j.done:
		}
		t.mu.Lock()
	}
	// Under the lock a pending job without a worker is one a store error
	// orphaned: a job that starts registers its worker under the lock.
	var err error
	if t.reports[reportID] == nil {
		var changed bool
		changed, err = o.st.ClearReportJob(ctx, owner, id, reportID)
		err = o.threadChanged(owner, id, changed, err)
	}
	t.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return o.GetReport(ctx, owner, id, reportID, 0)
}

// ReportReviseInput is POST /api/threads/{id}/reports/{report}/revisions:
// a section's new text, or a revision to restore. Base is the revision the
// person saw; it must still be the latest.
type ReportReviseInput struct {
	Base    int     `json:"base"`
	Section string  `json:"section,omitempty"`
	Body    *string `json:"body,omitempty"`
	Restore int     `json:"restore,omitempty"`
}

// ReviseReport saves a person's edit or restore as the report's next
// revision. A restore copies the old revision's content into a new one;
// history is never rewritten.
func (o *Orchestrator) ReviseReport(ctx context.Context, owner, id, reportID string, in ReportReviseInput) (*model.AgentReportView, bool, error) {
	edit := in.Section != "" || in.Body != nil
	switch {
	case in.Base < 1:
		return nil, false, fmt.Errorf("%w: base is the latest revision's number", ErrInvalid)
	case edit == (in.Restore > 0):
		return nil, false, fmt.Errorf("%w: send a section and its body, or a revision to restore", ErrInvalid)
	case edit && (!validSection(in.Section) || in.Body == nil):
		return nil, false, fmt.Errorf("%w: section is one of %s, with a body", ErrInvalid, strings.Join(model.ReportSectionKeys, ", "))
	case in.Restore < 0:
		return nil, false, fmt.Errorf("%w: restore names an earlier revision", ErrInvalid)
	}
	rev := store.ReportRevise{Base: in.Base, Section: in.Section, Restore: in.Restore, Limit: maxReportRevisions, MaxBytes: maxReportBytes}
	if in.Body != nil {
		rev.Body = strings.TrimSpace(strings.ReplaceAll(*in.Body, "\r\n", "\n"))
		if len(rev.Body) > maxReportBytes {
			return nil, false, reportErr(store.ErrReportTooLong)
		}
	}
	if err := o.checkThreadOpen(ctx, owner, id); err != nil {
		return nil, false, err
	}
	_, changed, err := o.st.ReviseReport(ctx, owner, id, reportID, rev)
	if err = o.threadChanged(owner, id, changed, err); err != nil {
		return nil, false, reportErr(err)
	}
	v, err := o.GetReport(ctx, owner, id, reportID, 0)
	return v, changed, err
}

// DeleteReport erases one of the owner's reports with every revision and
// stops a job running on it.
func (o *Orchestrator) DeleteReport(ctx context.Context, owner, id, reportID string) error {
	err := o.st.DeleteReport(ctx, owner, id, reportID)
	if err == nil {
		o.turns.mu.Lock()
		if j := o.turns.reports[reportID]; j != nil && j.owner == owner {
			j.stopped = true
			j.cancel()
		}
		o.turns.mu.Unlock()
	}
	return o.threadChanged(owner, id, err == nil, err)
}

// interruptReportJobs fails the jobs a previous process left pending, at
// boot: their answers are unknown and never replayed.
func (o *Orchestrator) interruptReportJobs(ctx context.Context) {
	pending, err := o.st.PendingReportJobs(ctx)
	if err != nil {
		o.log.Error("read interrupted Agent reports", "err", err)
		return
	}
	for _, p := range pending {
		_, changed, err := o.st.SettleReportJob(ctx, p.Owner, p.ID, p.Report, store.ReportJobResult{JobID: p.JobID, Failure: "interrupted"})
		if err = o.threadChanged(p.Owner, p.ID, changed, err); err != nil {
			o.log.Error("interrupt Agent report", "err", err)
		}
	}
}
