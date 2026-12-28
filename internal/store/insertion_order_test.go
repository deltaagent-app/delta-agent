package store

import (
	"context"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// The wall clock can step backwards between two inserts (WSL2 time sync steps
// it back about 0.1 s every 30 s). These lookups pick the row inserted last,
// whatever its created_at says. Each test inserts the second row 100 ms
// "earlier" than the first and gives it the id that also sorts lower, so
// neither created_at nor id can pick it.

func TestLatestSecretRequestIsTheLastInsertedWhenTheClockStepsBack(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	project, err := s.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	sec, err := s.CreateSecret(ctx, SecretRecord{
		Secret: model.Secret{ProjectID: project.ID, Name: "STRIPE_KEY"}, SealedValue: "v1:sealed",
	})
	if err != nil {
		t.Fatalf("CreateSecret: %v", err)
	}
	mustCreateTask(t, s, "tsk_a", t.TempDir(), model.TaskRunning, time.Now())

	request := func(id, reason string, created time.Time) {
		t.Helper()
		if _, err := s.CreateSecretRequest(ctx, model.SecretRequest{
			ID: id, ProjectID: project.ID, TaskID: "tsk_a", SecretID: sec.ID,
			SecretName: sec.Name, Reason: reason, CreatedAt: created,
		}); err != nil {
			t.Fatalf("CreateSecretRequest(%s): %v", id, err)
		}
	}
	request("sreq_b", "first", testBase)
	request("sreq_a", "second", testBase.Add(-100*time.Millisecond))

	latest, err := s.LatestSecretRequest(ctx, "tsk_a", sec.ID)
	if err != nil || latest == nil || latest.ID != "sreq_a" {
		t.Fatalf("latest = %+v, %v; want the second request sreq_a", latest, err)
	}
}

func TestLatestAgentSetupIsTheLastInsertedWhenTheClockStepsBack(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	setup := func(id, taskID string, created time.Time) {
		t.Helper()
		if _, err := s.CreateAgentSetup(ctx, model.AgentSetup{
			ID: id, ProjectID: "prj_a", TaskID: taskID, CreatedAt: created,
		}); err != nil {
			t.Fatalf("CreateAgentSetup(%s): %v", id, err)
		}
	}
	setup("set_b", "tsk_1", testBase)
	setup("set_a", "tsk_2", testBase.Add(-100*time.Millisecond))

	latest, err := s.LatestAgentSetup(ctx, "prj_a")
	if err != nil || latest.ID != "set_a" {
		t.Fatalf("latest = %+v, %v; want the second session set_a", latest, err)
	}
}

func TestScheduleLastTaskIsTheLastInsertedWhenTheClockStepsBack(t *testing.T) {
	k := newInsightSeed(t)
	now, at := insightClock(t)
	created := at(time.November, 24, 2, 0)

	k.schedule("sch_nightly", "prj_a", "Nightly", true)
	k.task(seedTask{id: "tsk_b", schedule: "sch_nightly", status: "done", created: created})
	k.task(seedTask{id: "tsk_a", schedule: "sch_nightly", status: "review", created: created.Add(-100 * time.Millisecond)})

	got := k.insights(now, 3).Schedules
	if len(got) != 1 || got[0].Last == nil {
		t.Fatalf("schedules = %+v, want nightly with a last task", got)
	}
	if last := got[0].Last; last.TaskID != "tsk_a" || last.Outcome != "review" {
		t.Fatalf("nightly last = %+v, want the second task tsk_a (review)", last)
	}
}
