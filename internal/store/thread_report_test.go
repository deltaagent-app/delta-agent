package store

import (
	"errors"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

// reportSections are five sections, each holding word.
func reportSections(word string) []model.ReportSection {
	var out []model.ReportSection
	for _, key := range model.ReportSectionKeys {
		out = append(out, model.ReportSection{Key: key, Body: key + " " + strings.Repeat(word+" ", 40)})
	}
	return out
}

// generatedReport creates a report on thread and settles its generation
// with sections holding word.
func generatedReport(t *testing.T, s *Store, owner, thread, word string) *model.AgentReport {
	t.Helper()
	ctx := t.Context()
	r, created, err := s.CreateReport(ctx, owner, thread, NewReport{ClientID: "c-" + word, Title: "t", JobID: "job-" + word, Limit: 20})
	if err != nil || !created {
		t.Fatalf("create report: %v, created %v", err, created)
	}
	n, changed, err := s.SettleReportJob(ctx, owner, thread, r.ID, ReportJobResult{
		JobID: "job-" + word, Title: word + " title", Sections: reportSections(word),
		Basis: model.ReportBasis{Turns: 3, Files: []model.ReportBasisFile{{Name: word + ".csv", Kind: "csv", Included: "all rows"}}},
		Limit: 200, MaxBytes: 64 << 10,
	})
	if err != nil || !changed || n != 1 {
		t.Fatalf("settle the generation: revision %d, changed %v, %v", n, changed, err)
	}
	return r
}

func TestDeletingReportsErasesThem(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	op := model.ActorOperator
	const (
		removed = "bilbyreport4471"
		gone    = "numbatreport9014"
		kept    = "quokkareport2287"
		edited  = "bandicootedit6603"
		inGap   = "kowarigap5512"
	)
	ids := seedThreads(t, s, seeded{kept, op}, seeded{gone, op})
	extra := generatedReport(t, s, op, ids[kept], removed)
	r := generatedReport(t, s, op, ids[kept], kept)
	goneReport := generatedReport(t, s, op, ids[gone], gone)
	body := "Corrected figure: " + strings.Repeat(edited+" ", 30)
	if _, _, err := s.ReviseReport(ctx, op, ids[gone], goneReport.ID, ReportRevise{Base: 1, Section: model.ReportTables,
		Body: body, Limit: 200, MaxBytes: 64 << 10}); err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{removed, gone, kept, edited} {
		if onDisk(t, s, word) == 0 {
			t.Fatalf("the seeded database holds no %s: the checks below would prove nothing", word)
		}
	}

	if err := s.DeleteReport(ctx, op, ids[kept], extra.ID); err != nil {
		t.Fatal(err)
	}
	if n := onDisk(t, s, removed); n != 0 {
		t.Errorf("the deleted report's text is on disk %d times", n)
	}
	if err := s.DeleteReport(ctx, op, ids[kept], extra.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("deleting it again: %v, want not found", err)
	}

	plantInGap(t, s, "agent_report_revision", inGap)
	s.ScrubCheckpoint(ctx)
	if onDisk(t, s, inGap) == 0 {
		t.Fatalf("%s is not on disk: the check below would prove nothing", inGap)
	}
	if err := s.DeleteThread(ctx, op, ids[gone]); err != nil {
		t.Fatal(err)
	}
	// Every revision went with the thread, the edited one too.
	for _, word := range []string{gone, edited, inGap} {
		if n := onDisk(t, s, word); n != 0 {
			t.Errorf("%s is on disk %d times after the thread's deletion", word, n)
		}
	}
	var left int
	if err := s.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM agent_report WHERE thread_id = ?) +
		(SELECT count(*) FROM agent_report_revision WHERE thread_id = ?)`, ids[gone], ids[gone]).Scan(&left); err != nil || left != 0 {
		t.Fatalf("rows left of the deleted thread's reports: %d, %v", left, err)
	}
	if err := s.integrityCheck(ctx); err != nil {
		t.Fatal(err)
	}
	v, err := s.GetReport(ctx, op, ids[kept], r.ID, 0)
	if err != nil || v.Revision == nil || !strings.Contains(v.Revision.Sections[0].Body, kept) {
		t.Fatalf("the kept report: %v, %+v", err, v)
	}
	if got := secureDelete(t, s); got != 0 {
		t.Errorf("secure_delete = %d afterwards, want the connection's 0 back", got)
	}
}

func TestReportRevisions(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	op := model.ActorOperator
	ids := seedThreads(t, s, seeded{"report", op})
	id := ids["report"]
	r := generatedReport(t, s, op, id, "first")
	limits := func(in ReportRevise) ReportRevise {
		in.Limit, in.MaxBytes = 200, 64<<10
		return in
	}

	// Correcting a figure is a new revision holding the other sections.
	n, changed, err := s.ReviseReport(ctx, op, id, r.ID, limits(ReportRevise{Base: 1, Section: model.ReportTables, Body: "| Units | 27 |"}))
	if err != nil || !changed || n != 2 {
		t.Fatalf("edit: %d %v %v", n, changed, err)
	}
	// The same text again saves nothing.
	if n, changed, err = s.ReviseReport(ctx, op, id, r.ID, limits(ReportRevise{Base: 2, Section: model.ReportTables, Body: "| Units | 27 |"})); err != nil || changed || n != 2 {
		t.Fatalf("an unchanged edit: %d %v %v", n, changed, err)
	}
	// An edit from an older revision is refused: someone saved since.
	if _, _, err = s.ReviseReport(ctx, op, id, r.ID, limits(ReportRevise{Base: 1, Section: model.ReportSummary, Body: "x"})); !errors.Is(err, ErrReportStale) {
		t.Fatalf("a stale edit: %v", err)
	}

	// Restoring revision 1 adds revision 3 with its content.
	n, changed, err = s.ReviseReport(ctx, op, id, r.ID, limits(ReportRevise{Base: 2, Restore: 1}))
	if err != nil || !changed || n != 3 {
		t.Fatalf("restore: %d %v %v", n, changed, err)
	}
	v, err := s.GetReport(ctx, op, id, r.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if v.Revisions != 3 || len(v.History) != 3 || v.History[0].Kind != model.ReportRestored || v.History[0].RestoredFrom != 1 {
		t.Fatalf("history after the restore: %+v", v.History)
	}
	first, err := s.GetReport(ctx, op, id, r.ID, 1)
	if err != nil {
		t.Fatal(err)
	}
	for i := range first.Revision.Sections {
		if first.Revision.Sections[i] != v.Revision.Sections[i] {
			t.Fatalf("restored section %d: %+v, want %+v", i, v.Revision.Sections[i], first.Revision.Sections[i])
		}
	}
	if len(v.Revision.Basis.Files) != 1 || v.Revision.Basis.Turns != 3 {
		t.Fatalf("a restore keeps the basis of what it copies: %+v", v.Revision.Basis)
	}
	edited, err := s.GetReport(ctx, op, id, r.ID, 2)
	if err != nil || edited.Revision.Sections[2].Body != "| Units | 27 |" || edited.Revision.Kind != model.ReportEdited {
		t.Fatalf("revision 2 is still the edit: %v %+v", err, edited.Revision)
	}
	if _, err := s.GetReport(ctx, op, id, r.ID, 9); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a revision the report lacks: %v", err)
	}

	// A refine is pending: edits wait for it, and a stale answer settles nothing.
	if _, err := s.StartReportJob(ctx, op, id, r.ID, ReportJobStart{Kind: model.ReportJobRefine, Section: model.ReportSummary,
		Instruction: "shorter", JobID: "job-2", Base: 3, Limit: 200}); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.ReviseReport(ctx, op, id, r.ID, limits(ReportRevise{Base: 3, Restore: 2})); !errors.Is(err, ErrReportBusy) {
		t.Fatalf("an edit during a job: %v", err)
	}
	if _, err := s.StartReportJob(ctx, op, id, r.ID, ReportJobStart{Kind: model.ReportJobGenerate, JobID: "job-3", Base: 3, Limit: 200}); !errors.Is(err, ErrReportBusy) {
		t.Fatalf("a second job: %v", err)
	}
	if _, changed, err = s.SettleReportJob(ctx, op, id, r.ID, ReportJobResult{JobID: "job-old", Sections: reportSections("late"), Limit: 200}); err != nil || changed {
		t.Fatalf("a superseded job's answer: %v %v", changed, err)
	}
	n, changed, err = s.SettleReportJob(ctx, op, id, r.ID, ReportJobResult{JobID: "job-2", Sections: reportSections("short"), Limit: 200, MaxBytes: 64 << 10})
	if err != nil || !changed || n != 4 {
		t.Fatalf("the refine: %d %v %v", n, changed, err)
	}
	v, err = s.GetReport(ctx, op, id, r.ID, 0)
	if err != nil || v.Job != nil || v.History[0].Kind != model.ReportRefined || v.History[0].Section != model.ReportSummary {
		t.Fatalf("after the refine: %v %+v %+v", err, v.Job, v.History[0])
	}

	// A failed job keeps its notice until a change or a dismissal.
	if _, err := s.StartReportJob(ctx, op, id, r.ID, ReportJobStart{Kind: model.ReportJobGenerate, JobID: "job-4", Base: 4, Limit: 200}); err != nil {
		t.Fatal(err)
	}
	if _, changed, err = s.SettleReportJob(ctx, op, id, r.ID, ReportJobResult{JobID: "job-4", Failure: "provider_failed"}); err != nil || !changed {
		t.Fatalf("fail the job: %v %v", changed, err)
	}
	v, _ = s.GetReport(ctx, op, id, r.ID, 0)
	if v.Job == nil || v.Job.State != "failed" || v.Job.Failure != "provider_failed" || v.Revisions != 4 {
		t.Fatalf("a failed job: %+v", v.Job)
	}
	if changed, err := s.ClearReportJob(ctx, op, id, r.ID); err != nil || !changed {
		t.Fatalf("dismiss: %v %v", changed, err)
	}

	// An archived thread is read-only, except for deletion.
	archived := true
	if _, _, err := s.UpdateThread(ctx, op, id, ThreadPatch{Archived: &archived}); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.ReviseReport(ctx, op, id, r.ID, limits(ReportRevise{Base: 4, Restore: 1})); !errors.Is(err, ErrThreadConflict) {
		t.Fatalf("an edit in an archived thread: %v", err)
	}
	if _, _, err := s.CreateReport(ctx, op, id, NewReport{ClientID: "c-new", Title: "t", JobID: "j", Limit: 20}); !errors.Is(err, ErrThreadConflict) {
		t.Fatalf("a report in an archived thread: %v", err)
	}
	// A retry of an earlier create still answers with its report.
	again, created, err := s.CreateReport(ctx, op, id, NewReport{ClientID: "c-first", Title: "t", JobID: "j", Limit: 20})
	if err != nil || created || again.ID != r.ID {
		t.Fatalf("a retried create: %v %v %+v", err, created, again)
	}
	if err := s.DeleteReport(ctx, op, id, r.ID); err != nil {
		t.Fatal(err)
	}
}

func TestReportsBelongToTheThreadOwner(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	user := func(name string) string {
		t.Helper()
		u, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: name, Role: "operator"}})
		if err != nil {
			t.Fatal(err)
		}
		return u.ID
	}
	ada, bob := user("ada"), user("bob")
	ids := seedThreads(t, s, seeded{"adathread", ada})
	r := generatedReport(t, s, ada, ids["adathread"], "adas")
	if _, err := s.GetReport(ctx, bob, ids["adathread"], r.ID, 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("another person reads the report: %v", err)
	}
	if _, err := s.ListReports(ctx, bob, ids["adathread"]); !errors.Is(err, ErrNotFound) {
		t.Errorf("another person lists the reports: %v", err)
	}
	if _, _, err := s.ReviseReport(ctx, bob, ids["adathread"], r.ID, ReportRevise{Base: 1, Restore: 1, Limit: 200}); !errors.Is(err, ErrNotFound) {
		t.Errorf("another person edits the report: %v", err)
	}
	if err := s.DeleteReport(ctx, bob, ids["adathread"], r.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("another person deletes the report: %v", err)
	}
	// The operator identity is no wildcard either.
	if _, err := s.GetReport(ctx, model.ActorOperator, ids["adathread"], r.ID, 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("the operator reads a person's report: %v", err)
	}
	// Even its owner reaches it only through its own thread.
	other := seedThreads(t, s, seeded{"adaother", ada})
	if _, err := s.GetReport(ctx, ada, other["adaother"], r.ID, 0); !errors.Is(err, ErrNotFound) {
		t.Errorf("the report through another thread: %v", err)
	}
	if list, err := s.ListReports(ctx, ada, ids["adathread"]); err != nil || len(list) != 1 {
		t.Errorf("the owner's list: %v %+v", err, list)
	}
}

func TestPendingReportJobs(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	op := model.ActorOperator
	ids := seedThreads(t, s, seeded{"pending", op})
	r, _, err := s.CreateReport(ctx, op, ids["pending"], NewReport{ClientID: "c", Title: "t", JobID: "job-1", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := s.PendingReportJobs(ctx)
	if err != nil || len(pending) != 1 || pending[0] != (PendingReportJob{Owner: op, ID: ids["pending"], Report: r.ID, JobID: "job-1"}) {
		t.Fatalf("pending jobs: %v %+v", err, pending)
	}
	if _, changed, err := s.SettleReportJob(ctx, op, ids["pending"], r.ID, ReportJobResult{JobID: "job-1", Failure: "interrupted"}); err != nil || !changed {
		t.Fatal(changed, err)
	}
	if pending, _ = s.PendingReportJobs(ctx); len(pending) != 0 {
		t.Fatalf("still pending: %+v", pending)
	}
	if _, _, err := s.CreateReport(ctx, op, ids["pending"], NewReport{ClientID: "c2", Title: "t", JobID: "j", Limit: 1}); !errors.Is(err, ErrReportsFull) {
		t.Fatalf("over the limit: %v", err)
	}
}
