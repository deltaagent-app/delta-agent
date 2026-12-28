package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/config"
	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/pack"
	"deltaagent.app/delta-agent/internal/store"
)

func TestCLIPackExportPreviewImportRoundTrip(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbA := filepath.Join(dir, "a.db")
	dbB := filepath.Join(dir, "b.db")

	stA, err := store.Open(dbA)
	if err != nil {
		t.Fatal(err)
	}
	defer stA.Close()
	projA, err := stA.CreateProject(ctx, model.Project{Name: "Source", Path: filepath.Join(dir, "src")})
	if err != nil {
		t.Fatal(err)
	}
	skill, err := stA.CreateSkill(ctx, model.Skill{
		ProjectID:    projA.ID,
		Name:         "Go style",
		Description:  "Idiomatic Go",
		Instructions: "Keep functions concise.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stA.CreateRubric(ctx, model.Rubric{
		ProjectID: projA.ID, Name: "Done check", Criteria: []string{"Tests pass"},
	}); err != nil {
		t.Fatal(err)
	}

	// Named agents were archived: none can be exported.
	if _, err := buildPackExportRequest(ctx, stA, projA.ID, "", "", false, []string{"Reviewer"}, nil, nil, nil); err == nil ||
		!strings.Contains(err.Error(), "archived") {
		t.Fatalf("export of a named agent = %v, want a refusal", err)
	}
	req, err := buildPackExportRequest(ctx, stA, projA.ID, "", "", false, nil, []string{skill.ID}, []string{"Done check"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	exported, err := orchestrator.ExportPackOffline(ctx, stA, projA.ID, req)
	if err != nil {
		t.Fatal(err)
	}
	// A pack made before that still carries its agents.
	exported.Profiles = []pack.Profile{{Name: "Reviewer", Role: "Code reviewer", Skills: []string{"Go style"}}}
	packDir := filepath.Join(dir, "reviewer-pack")
	if err := pack.WriteDir(packDir, *exported); err != nil {
		t.Fatal(err)
	}

	// Import into second database.
	stB, err := store.Open(dbB)
	if err != nil {
		t.Fatal(err)
	}
	defer stB.Close()
	projB, err := stB.CreateProject(ctx, model.Project{Name: "Dest", Path: filepath.Join(dir, "dst")})
	if err != nil {
		t.Fatal(err)
	}
	loaded, _, cleanup, err := loadPackSource(ctx, packDir)
	if err != nil {
		t.Fatal(err)
	}
	if cleanup != nil {
		defer cleanup()
	}
	preview, err := orchestrator.PreviewPackOffline(ctx, config.Defaults(), stB, projB.ID, loaded)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	printPackPreview(&buf, preview, "abcdef1234567")
	out := buf.String()
	if !strings.Contains(out, "+ skill") || !strings.Contains(out, "- agent") || !strings.Contains(out, "Reviewer") ||
		!strings.Contains(out, "1 left out") || !strings.Contains(out, "abcdef1") {
		t.Fatalf("unexpected preview output:\n%s", out)
	}
	res, err := orchestrator.ImportPackOffline(ctx, config.Defaults(), stB, projB.ID, loaded, orchestrator.PackImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Created != 2 || len(res.Skills) != 1 || len(res.Rubrics) != 1 ||
		len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], `agent "Reviewer" was left out`) {
		t.Fatalf("unexpected import result: %+v", res)
	}
}
