package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// seedPlan drafts a plan with word in all its texts and returns its thread.
func seedPlan(t *testing.T, s *Store, owner, project, word string) (thread string, plan *model.AgentPlan) {
	t.Helper()
	ctx := t.Context()
	th, err := s.CreateThread(ctx, owner, "Plans")
	if err != nil {
		t.Fatal(err)
	}
	turn, _, err := s.StartThreadTurn(ctx, owner, th.ID, "first", "question", 0)
	if err != nil {
		t.Fatal(err)
	}
	issue := model.PlanIssue{Title: word, Description: word, Labels: []string{word}}
	plan, added, err := s.DraftPlan(ctx, owner, th.ID, "key", model.AgentPlan{Turn: turn.Seq, ProjectID: project, Parent: issue,
		Items: []model.PlanItem{{ID: "a", PlanIssue: issue, Difficulty: "small", Reason: word}, {ID: "b", PlanIssue: issue, Difficulty: "small", BlockedBy: []string{"a"}}}})
	if err != nil || !added {
		t.Fatalf("draft: %v, added %v", err, added)
	}
	return th.ID, plan
}

func fileSeeded(t *testing.T, s *Store, owner, thread string, p *model.AgentPlan, on bool) (*model.AgentPlan, []string, error) {
	t.Helper()
	iss := model.Issue{ProjectID: p.ProjectID, Title: "An issue", Status: model.IssueTodo, Source: model.IssueSourceAgentThread}
	return s.FilePlan(t.Context(), PlanFiling{Owner: owner, ThreadID: thread, PlanID: p.ID, Revision: p.Revision, From: model.PlanDraft, ProjectID: p.ProjectID,
		Parent: iss, Items: map[string]model.Issue{"a": iss, "b": iss}, Start: PlanStart{On: on, Level: model.AutonomyManage}}, "ATL")
}

// A plan is as private as its thread: whatever takes it away leaves none of
// its text on disk, and nobody else's plan with it.
func TestDeletingAPlanErasesIt(t *testing.T) {
	for name, remove := range map[string]func(ctx context.Context, s *Store, thread, plan string) error{
		"discard": func(ctx context.Context, s *Store, thread, plan string) error {
			return s.DeletePlanDraft(ctx, "usr_ada", thread, plan)
		},
		"thread": func(ctx context.Context, s *Store, thread, _ string) error {
			return s.DeleteThread(ctx, "usr_ada", thread)
		},
		"project": func(ctx context.Context, s *Store, _, _ string) error { return s.DeleteProject(ctx, "prj_atlas") },
		"person":  func(ctx context.Context, s *Store, _, _ string) error { return s.DeleteUser(ctx, "usr_ada") },
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestStore(t)
			ctx := t.Context()
			const gone, kept = "numbatplan5521", "quokkaplan6632"
			setupProject(t, s, "prj_atlas")
			setupProject(t, s, "prj_pulse")
			for _, id := range []string{"usr_ada", "usr_bob"} {
				if _, err := s.CreateUser(ctx, UserRecord{User: model.User{ID: id, Username: id, Role: "admin", AllProjects: true, CreatedAt: time.Now().UTC()}}); err != nil {
					t.Fatal(err)
				}
			}
			thread, plan := seedPlan(t, s, "usr_ada", "prj_atlas", gone)
			other, theirs := seedPlan(t, s, "usr_bob", "prj_pulse", kept)
			// An earlier text of it goes as well.
			next := *plan
			next.Parent.Title = "short"
			if _, _, err := s.RevisePlan(ctx, "usr_ada", thread, next, true); err != nil {
				t.Fatal(err)
			}
			if onDisk(t, s, gone) == 0 {
				t.Fatal("nothing was written: the test proves nothing")
			}
			if err := remove(ctx, s, thread, plan.ID); err != nil {
				t.Fatal(err)
			}
			if n := onDisk(t, s, gone); n != 0 {
				t.Errorf("%d copies left on disk", n)
			}
			if _, err := s.GetAgentPlan(ctx, "usr_ada", thread, plan.ID); !errors.Is(err, ErrNotFound) {
				t.Errorf("the plan: %v", err)
			}
			if p, err := s.GetAgentPlan(ctx, "usr_bob", other, theirs.ID); err != nil || p.Parent.Title != kept {
				t.Errorf("the other one: %+v, %v", p, err)
			}
		})
	}
}

// Of two changes made from the same revision one is kept; the other is told.
func TestPlanRevisions(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	setupProject(t, s, "prj_atlas")
	const owner = model.ActorOperator
	thread, plan := seedPlan(t, s, owner, "prj_atlas", "First")
	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Go(func() {
			next := *plan
			next.Parent.Title = string(rune('A' + i))
			_, _, errs[i] = s.RevisePlan(ctx, owner, thread, next, true)
		})
	}
	wg.Wait()
	kept := 0
	for _, err := range errs {
		if err == nil {
			kept++
		} else if !errors.Is(err, ErrPlanStale) {
			t.Fatal(err)
		}
	}
	now, err := s.GetAgentPlan(ctx, owner, thread, plan.ID)
	if kept != 1 || err != nil || now.Revision != 2 || !now.Edited {
		t.Fatalf("%d kept, %+v, %v", kept, now, err)
	}
	// Only the turn that runs drafts and revises.
	next := *now
	next.Turn++
	next.Parent.Title = "By another turn"
	if _, _, err := s.RevisePlan(ctx, owner, thread, next, false); !errors.Is(err, ErrThreadConflict) {
		t.Fatalf("a turn that does not run: %v", err)
	}
	if _, _, err := s.DraftPlan(ctx, owner, thread, "other", model.AgentPlan{Turn: now.Turn, Parent: now.Parent, Items: now.Items, ProjectID: "prj_atlas"}); !errors.Is(err, ErrPlanOpen) {
		t.Fatalf("a second open plan: %v", err)
	}
}

// Filing is one step with the plan, and what waits is recorded only while its
// work starts by itself.
func TestFilingAndStartingAPlan(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	setupProject(t, s, "prj_atlas")
	const owner = model.ActorOperator
	thread, plan := seedPlan(t, s, owner, "prj_atlas", "First")
	if _, _, err := s.SetPlanStarts(ctx, owner, thread, plan.ID, PlanStart{On: true}); !errors.Is(err, ErrPlanState) {
		t.Fatalf("a draft starts: %v", err)
	}
	old := *plan
	old.Revision = 9
	if _, _, err := fileSeeded(t, s, owner, thread, &old, true); !errors.Is(err, ErrPlanStale) {
		t.Fatalf("another revision: %v", err)
	}
	made, filed, err := fileSeeded(t, s, owner, thread, plan, true)
	if err != nil || len(filed) != 3 || made.State != model.PlanCreated || made.Starts != model.PlanStartsOn || made.StartsLevel != model.AutonomyManage {
		t.Fatalf("filed %v, %+v, %v", filed, made, err)
	}
	if _, again, err := fileSeeded(t, s, owner, thread, plan, false); err != nil || len(again) != 0 {
		t.Fatalf("filed again: %v, %v", again, err)
	}
	b, err := s.GetIssue(ctx, made.Items[1].IssueID)
	if err != nil || b.ParentID != made.Parent.IssueID || !slices.Equal(b.BlockedBy, []string{made.Items[0].IssueID}) {
		t.Fatalf("the second: %+v, %v", b, err)
	}

	waits := map[string]*model.PlanWait{"b": {Why: model.PlanWaitBlocked, Issues: []model.IssueRef{{ID: filed[1]}}}}
	for i, want := range []bool{true, false} {
		if changed, err := s.SetPlanWaits(ctx, thread, plan.ID, nil, waits); err != nil || changed != want {
			t.Fatalf("waits %d: %v, %v", i, changed, err)
		}
	}
	start := model.AgentAction{ID: "act_one", Name: "start_issue", Title: "First", Input: json.RawMessage(`{}`), ProjectID: "prj_atlas", TargetID: filed[1], TaskID: "tsk_one"}
	if _, begun, err := s.BeginPlanStart(ctx, owner, thread, plan.ID, start); err != nil || !begun {
		t.Fatalf("begun %v, %v", begun, err)
	}
	if _, begun, err := s.BeginPlanStart(ctx, owner, thread, plan.ID, start); err != nil || begun {
		t.Fatalf("begun twice: %v, %v", begun, err)
	}
	if _, err := s.MoveAgentAction(ctx, owner, thread, "act_one", model.ActionRunning, model.ActionFailed, "", "why"); err != nil {
		t.Fatal(err)
	}
	if a, begun, err := s.BeginPlanStart(ctx, owner, thread, plan.ID, start); err != nil || !begun || a.State != model.ActionRunning || a.Error != "" {
		t.Fatalf("after a failure: %+v, %v, %v", a, begun, err)
	}
	start.ID, start.TaskID = "act_two", "tsk_two"
	if err := s.PauseAgent(ctx, owner, "", true); err != nil {
		t.Fatal(err)
	}
	if _, begun, err := s.BeginPlanStart(ctx, owner, thread, plan.ID, start); err != nil || begun {
		t.Fatalf("begun for a paused agent: %v, %v", begun, err)
	}
	if err := s.PauseAgent(ctx, owner, "", false); err != nil {
		t.Fatal(err)
	}
	stopped, _, err := s.SetPlanStarts(ctx, owner, thread, plan.ID, PlanStart{})
	if err != nil || stopped.Starts != model.PlanStartsStopped || stopped.Items[1].Wait != nil {
		t.Fatalf("stopped %+v, %v", stopped, err)
	}
	if _, begun, err := s.BeginPlanStart(ctx, owner, thread, plan.ID, start); err != nil || begun {
		t.Fatalf("begun after the stop: %v, %v", begun, err)
	}
	if changed, err := s.SetPlanWaits(ctx, thread, plan.ID, nil, waits); err != nil || changed {
		t.Fatalf("a stopped plan waits: %v, %v", changed, err)
	}
	if list, err := s.StartingPlans(ctx); err != nil || len(list) != 0 {
		t.Fatalf("starting %+v, %v", list, err)
	}
}

// A database from before plans opens and holds one.
func TestAgentPlanUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plans.db")
	old := migrateSchema(t, path, 117)
	if _, err := old.db.ExecContext(t.Context(), `INSERT INTO agent_thread(id, title, created_at, updated_at) VALUES ('thr_old', 'Before', 1, 1)`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if plans, err := s.AgentPlans(t.Context(), model.ActorOperator, "thr_old"); err != nil || len(plans) != 0 {
		t.Fatalf("plans of an old thread: %v, %v", plans, err)
	}
	setupProject(t, s, "prj_atlas")
	seedPlan(t, s, model.ActorOperator, "prj_atlas", "New")
}
