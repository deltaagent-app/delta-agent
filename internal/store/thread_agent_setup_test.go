package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func setupProject(t *testing.T, s *Store, id string) {
	t.Helper()
	now := time.Now().UTC()
	if _, err := s.CreateProject(t.Context(), model.Project{ID: id, Name: id, Path: t.TempDir(), CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
}

// seedSetup writes word in every place a setup keeps text: answers, a
// proposal that was replaced, requests, files, a created agent's name.
func seedSetup(t *testing.T, s *Store, owner, project, word string) model.ProposedAgent {
	t.Helper()
	ctx := t.Context()
	if _, err := s.UpdateThreadAgentSetup(ctx, owner, project, ThreadAgentSetupPatch{Answers: &model.ThreadAgentSetupAnswers{Goal: strings.Repeat(word+" goal ", 300)}}); err != nil {
		t.Fatal(err)
	}
	var a model.ProposedAgent
	for i := range 3 {
		job := word + string(rune('a'+i))
		if _, started, err := s.StartThreadAgentSetup(ctx, owner, project, ThreadAgentSetupStart{ClientID: job, JobID: job, Request: word + " request", Revision: i}); err != nil || !started {
			t.Fatal(started, err)
		}
		a = model.ProposedAgent{ID: "tag_" + job, Name: word, Purpose: word, Instructions: strings.Repeat(word+" does ", 200*(3-i)), Reason: word, Autonomy: model.AutonomyManage}
		if changed, err := s.SettleThreadAgentSetup(ctx, owner, project, ThreadAgentSetupResult{JobID: job, Summary: word, Agents: []model.ProposedAgent{a},
			Read: true, Files: []model.ThreadAgentSetupFile{{Path: word + ".md"}}, Listed: 3}); err != nil || !changed {
			t.Fatal(changed, err)
		}
	}
	return a
}

// Starting over, deleting the project (with or without its tasks) and
// deleting the person each leave nothing of a setup on disk, and leave the
// setup of another project or person alone.
func TestDeletingASetupErasesIt(t *testing.T) {
	for name, remove := range map[string]func(ctx context.Context, s *Store, owner, project string) error{
		"start over": func(ctx context.Context, s *Store, owner, project string) error {
			return s.DeleteThreadAgentSetup(ctx, owner, project)
		},
		"project": func(ctx context.Context, s *Store, _, project string) error { return s.DeleteProject(ctx, project) },
		"person":  func(ctx context.Context, s *Store, owner, _ string) error { return s.DeleteUser(ctx, owner) },
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestStore(t)
			ctx := t.Context()
			const gone, kept = "numbatsetup5521", "quokkasetup6632"
			setupProject(t, s, "prj_atlas")
			setupProject(t, s, "prj_pulse")
			now := time.Now().UTC()
			for _, id := range []string{"usr_ada", "usr_bob"} {
				if _, err := s.CreateUser(ctx, UserRecord{User: model.User{ID: id, Username: id, Role: "admin", AllProjects: true, CreatedAt: now}}); err != nil {
					t.Fatal(err)
				}
			}
			seedSetup(t, s, "usr_ada", "prj_atlas", gone)
			seedSetup(t, s, "usr_bob", "prj_pulse", kept)
			if onDisk(t, s, gone) == 0 {
				t.Fatal("nothing was written: the test proves nothing")
			}
			if err := remove(ctx, s, "usr_ada", "prj_atlas"); err != nil {
				t.Fatal(err)
			}
			if n := onDisk(t, s, gone); n != 0 {
				t.Errorf("%d copies left on disk", n)
			}
			if _, err := s.ThreadAgentSetup(ctx, "usr_ada", "prj_atlas"); !errors.Is(err, ErrNotFound) {
				t.Errorf("the row: %v", err)
			}
			if v, err := s.ThreadAgentSetup(ctx, "usr_bob", "prj_pulse"); err != nil || v.Revision != 3 || v.Agents[0].Name != kept {
				t.Errorf("the other one: %+v, %v", v, err)
			}
		})
	}
}

// A proposed agent and the note that it was made are one write.
func TestCreateProposedAgentOnce(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const op = model.ActorOperator
	setupProject(t, s, "prj_atlas")
	a := seedSetup(t, s, op, "prj_atlas", "planner")
	row := model.ThreadAgent{Name: a.Name, Instructions: a.Instructions, ProjectIDs: []string{"prj_atlas"}, Autonomy: a.Autonomy}

	if _, _, err := s.CreateProposedAgent(ctx, op, "prj_atlas", a, row, 0); err == nil {
		t.Fatal("over the limit")
	}
	if v, err := s.ThreadAgentSetup(ctx, op, "prj_atlas"); err != nil || len(v.Made) != 0 {
		t.Fatalf("a refused agent counts as made: %+v, %v", v, err)
	}
	edited := a
	edited.Instructions = "Something else"
	if _, _, err := s.CreateProposedAgent(ctx, op, "prj_atlas", edited, row, 100); !errors.Is(err, ErrSetupStale) {
		t.Fatalf("an edit in between: %v", err)
	}
	if _, _, err := s.CreateProposedAgent(ctx, "usr_other", "prj_atlas", a, row, 100); !errors.Is(err, ErrNotFound) {
		t.Fatalf("somebody else's: %v", err)
	}
	var wg sync.WaitGroup
	made := make(chan bool, 8)
	for range 8 {
		wg.Go(func() {
			got, created, err := s.CreateProposedAgent(context.Background(), op, "prj_atlas", a, row, 100)
			if err != nil || got.ID != a.ID || !slices.Equal(got.ProjectIDs, row.ProjectIDs) {
				t.Errorf("create: %+v, %v", got, err)
			}
			made <- created
		})
	}
	wg.Wait()
	close(made)
	n := 0
	for created := range made {
		if created {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("created %d times", n)
	}
	if _, _, err := s.DeleteThreadAgent(ctx, op, a.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.CreateProposedAgent(ctx, op, "prj_atlas", a, row, 100); !errors.Is(err, ErrSetupAgentGone) {
		t.Fatalf("after deletion: %v", err)
	}
}

// A job settles once and only for the request that started it.
func TestSetupJobSettlesOnce(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const op = model.ActorOperator
	setupProject(t, s, "prj_atlas")
	seedSetup(t, s, op, "prj_atlas", "planner")
	if _, _, err := s.StartThreadAgentSetup(ctx, op, "prj_atlas", ThreadAgentSetupStart{ClientID: "x", JobID: "job_x", Revision: 3}); err != nil {
		t.Fatal(err)
	}
	pending, err := s.PendingThreadAgentSetups(ctx)
	if err != nil || !slices.Equal(pending, []PendingThreadAgentSetup{{Owner: op, Project: "prj_atlas", JobID: "job_x"}}) {
		t.Fatalf("pending: %+v, %v", pending, err)
	}
	if changed, err := s.SettleThreadAgentSetup(ctx, op, "prj_atlas", ThreadAgentSetupResult{JobID: "job_old", Failure: "late"}); err != nil || changed {
		t.Fatalf("another job settled it: %t, %v", changed, err)
	}
	for i, want := range []bool{true, false} {
		changed, err := s.SettleThreadAgentSetup(ctx, op, "prj_atlas", ThreadAgentSetupResult{JobID: "job_x", Failure: "provider_failed"})
		if err != nil || changed != want {
			t.Fatalf("settle %d: %t, %v", i, changed, err)
		}
	}
	v, err := s.ThreadAgentSetup(ctx, op, "prj_atlas")
	if err != nil || v.Revision != 3 || v.Job.Failure != "provider_failed" || len(v.Files) != 1 {
		t.Fatalf("after a failure: %+v, %v", v, err)
	}
}
