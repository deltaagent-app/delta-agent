package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestDialogRuleLifecycle(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	proj, err := s.CreateProject(ctx, model.Project{Name: "atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.CreateDialogRule(ctx, model.DialogRule{
		ProjectID: proj.ID, Kind: model.DialogRuleCommand, Match: model.DialogMatchPrefix,
		Pattern: "go test", Note: "tests", Enabled: true,
	})
	if err != nil {
		t.Fatalf("CreateDialogRule: %v", err)
	}
	if first.ID == "" || first.Uses != 0 || first.LastUsedAt != nil || !first.Enabled {
		t.Fatalf("created = %+v", first)
	}
	second, err := s.CreateDialogRule(ctx, model.DialogRule{
		ProjectID: proj.ID, Kind: model.DialogRuleEdit, Match: model.DialogMatchPath, Pattern: "docs/",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateDialogRule(ctx, model.DialogRule{ProjectID: "other", Kind: model.DialogRuleEdit, Match: model.DialogMatchPath, Pattern: "x", Enabled: true}); err != nil {
		t.Fatal(err)
	}

	enabled, err := s.ListDialogRules(ctx, DialogRuleFilter{ProjectID: proj.ID, EnabledOnly: true})
	if err != nil || len(enabled) != 1 || enabled[0].ID != first.ID {
		t.Fatalf("enabled rules = %+v, %v", enabled, err)
	}
	all, err := s.ListDialogRules(ctx, DialogRuleFilter{ProjectID: proj.ID})
	if err != nil || len(all) != 2 || all[0].ID != first.ID || all[1].ID != second.ID {
		t.Fatalf("rules = %+v, %v", all, err)
	}

	at := time.Now().UTC().Truncate(time.Millisecond)
	if err := s.MarkDialogRuleUsed(ctx, first.ID, at); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkDialogRuleUsed(ctx, first.ID, at); err != nil {
		t.Fatal(err)
	}
	// An edit keeps the counters.
	first.Pattern, first.Enabled = "go test ./...", false
	updated, err := s.UpdateDialogRule(ctx, *first)
	if err != nil {
		t.Fatalf("UpdateDialogRule: %v", err)
	}
	if updated.Pattern != "go test ./..." || updated.Enabled || updated.Uses != 2 || updated.LastUsedAt == nil || !updated.LastUsedAt.Equal(at) {
		t.Fatalf("updated = %+v", updated)
	}

	if err := s.DeleteDialogRule(ctx, second.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteDialogRule(ctx, second.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v, want not found", err)
	}
	// A rule deleted while it answered is not an error.
	if err := s.MarkDialogRuleUsed(ctx, second.ID, at); err != nil {
		t.Fatal(err)
	}

	exp, err := s.Export(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(exp.DialogRules) != 2 {
		t.Fatalf("exported rules = %+v", exp.DialogRules)
	}

	if err := s.DeleteProject(ctx, proj.ID); err != nil {
		t.Fatal(err)
	}
	if left, _ := s.ListDialogRules(ctx, DialogRuleFilter{ProjectID: proj.ID}); len(left) != 0 {
		t.Fatalf("rules left after the project was deleted: %+v", left)
	}
}
