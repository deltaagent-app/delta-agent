package store

import (
	"errors"
	"slices"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func preferenceScopes(list []model.ModelPreferences) []string {
	out := []string{}
	for _, p := range list {
		out = append(out, p.Scope+":"+p.ID)
	}
	return out
}

// Each scope is saved apart, for one person, and read from the widest to the
// narrowest. A list that is empty is not a list that is unset.
func TestModelPreferences(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	const op = model.ActorOperator
	ann, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "ann", Role: "operator"}})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := s.CreateThreadAgent(ctx, ann.ID, model.ThreadAgent{Name: "Lead"}, 5)
	if err != nil {
		t.Fatal(err)
	}
	set := func(owner, scope, id string, p model.ModelPreferences) model.ModelPreferences {
		t.Helper()
		p.PreferenceScope = model.PreferenceScope{Scope: scope, ID: id}
		got, err := s.SetModelPreferences(ctx, owner, p)
		if err != nil {
			t.Fatalf("set %s %s: %v", scope, id, err)
		}
		return got
	}
	claude := model.UsagePlan{Kind: "claude", Account: "default"}
	saved := set(ann.ID, model.PreferenceAgent, agent.ID, model.ModelPreferences{BlockedModels: []string{"claude-opus-5-5"}})
	if saved.Revision != 1 || saved.UpdatedAt == nil || saved.Plans != nil || saved.Families != nil ||
		saved.BlockedPlans == nil || !slices.Equal(saved.BlockedModels, []string{"claude-opus-5-5"}) {
		t.Fatalf("saved %+v", saved)
	}
	set(ann.ID, model.PreferenceProject, "prj_1", model.ModelPreferences{Families: []string{}})
	set(ann.ID, model.PreferenceEverywhere, "", model.ModelPreferences{Plans: []model.UsagePlan{claude}, Families: []string{"claude-opus"}})
	set(op, model.PreferenceEverywhere, "", model.ModelPreferences{BlockedPlans: []model.UsagePlan{claude}})

	got, err := s.ModelPreferencesFor(ctx, ann.ID, "prj_1", agent.ID)
	if want := []string{"everywhere:", "project:prj_1", "agent:" + agent.ID}; err != nil || !slices.Equal(preferenceScopes(got), want) {
		t.Fatalf("scopes %v, %v; want %v", preferenceScopes(got), err, want)
	}
	if !slices.Equal(got[0].Plans, []model.UsagePlan{claude}) || got[1].Families == nil || got[1].Plans != nil {
		t.Fatalf("read %+v", got)
	}
	if got, err := s.ModelPreferencesFor(ctx, ann.ID, "prj_other", ""); err != nil || len(got) != 1 {
		t.Fatalf("another project: %+v, %v", got, err)
	}
	if got, err := s.ListModelPreferences(ctx, op); err != nil || len(got) != 1 || len(got[0].BlockedPlans) != 1 {
		t.Fatalf("the operator's: %+v, %v", got, err)
	}

	// A change based on an older revision, and an agent of somebody else.
	stale := saved
	stale.Revision = 0
	if _, err := s.SetModelPreferences(ctx, ann.ID, stale); !errors.Is(err, ErrModelPreferencesChanged) {
		t.Fatalf("stale change: %v", err)
	}
	if _, err := s.SetModelPreferences(ctx, op, stale); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another person's agent: %v", err)
	}
	saved.BlockedModels = nil
	if again, err := s.SetModelPreferences(ctx, ann.ID, saved); err != nil || again.Revision != 2 || len(again.BlockedModels) != 0 {
		t.Fatalf("second change: %+v, %v", again, err)
	}

	// They go with the agent, then with the person, and nobody else's do.
	if _, _, err := s.DeleteThreadAgent(ctx, ann.ID, agent.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ListModelPreferences(ctx, ann.ID); err != nil || !slices.Equal(preferenceScopes(got), []string{"everywhere:", "project:prj_1"}) {
		t.Fatalf("after the agent: %v, %v", preferenceScopes(got), err)
	}
	if err := s.DeleteUser(ctx, ann.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM model_preference`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("%d rows left, %v; want the operator's", n, err)
	}
}
