package store

import (
	"context"
	"errors"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestSkillSourceLifecycle(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	project, err := s.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	src, err := s.CreateSkillSource(ctx, model.SkillSource{
		ProjectID: project.ID, Owner: "Acme", Repo: "Skills", Ref: "main", Path: "skills", CommitSHA: "abc",
	})
	if err != nil {
		t.Fatal(err)
	}
	if src.URL != "https://github.com/Acme/Skills/tree/main/skills" || src.SkillCount != 0 {
		t.Fatalf("source = %+v", src)
	}
	if _, err := s.CreateSkillSource(ctx, model.SkillSource{
		ProjectID: project.ID, Owner: "acme", Repo: "skills", Ref: "main", Path: "skills",
	}); err == nil {
		t.Fatal("a second source for the same repository, ref and folder was created")
	}
	found, err := s.FindSkillSource(ctx, project.ID, "ACME", "skills", "main", "skills")
	if err != nil || found.ID != src.ID {
		t.Fatalf("case-insensitive find = %+v, %v", found, err)
	}
	if _, err := s.FindSkillSource(ctx, project.ID, "acme", "skills", "", "skills"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("find with another ref: %v, want ErrNotFound", err)
	}

	skill, err := s.CreateSkill(ctx, model.Skill{
		ProjectID: project.ID, Name: "pdf", Instructions: "v1", Group: "acme/skills",
		SourceID: src.ID, SourcePath: "skills/pdf",
	})
	if err != nil {
		t.Fatal(err)
	}
	if skill.SourceID != src.ID || skill.SourcePath != "skills/pdf" {
		t.Fatalf("skill = %+v", skill)
	}
	// An edit in Delta Agent keeps the source link.
	skill.Tags = []string{"docs"}
	if skill, err = s.UpdateSkill(ctx, *skill); err != nil || skill.SourceID != src.ID {
		t.Fatalf("update = %+v, %v", skill, err)
	}
	changed, err := s.UpdateSkillFromSource(ctx, model.Skill{ID: skill.ID, Name: "pdf", Instructions: "v1"})
	if err != nil || changed {
		t.Fatalf("same text: changed=%v, %v", changed, err)
	}
	changed, err = s.UpdateSkillFromSource(ctx, model.Skill{ID: skill.ID, Name: "pdf", Instructions: "v2"})
	if err != nil || !changed {
		t.Fatalf("new text: changed=%v, %v", changed, err)
	}
	listed, err := s.ListSkills(ctx, SkillFilter{ProjectID: project.ID, SourceID: src.ID})
	if err != nil || len(listed) != 1 || listed[0].Instructions != "v2" || listed[0].Tags[0] != "docs" {
		t.Fatalf("listed = %+v, %v", listed, err)
	}
	sources, err := s.ListSkillSources(ctx, project.ID)
	if err != nil || len(sources) != 1 || sources[0].SkillCount != 1 {
		t.Fatalf("sources = %+v, %v", sources, err)
	}
	if err := s.MarkSkillSourcePulled(ctx, src.ID, "def", src.CreatedAt.Add(1e9)); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetSkillSource(ctx, src.ID); got.CommitSHA != "def" || !got.PulledAt.After(src.PulledAt) {
		t.Fatalf("after pull = %+v", got)
	}
	export, err := s.Export(ctx)
	if err != nil || len(export.SkillSources) != 1 {
		t.Fatalf("export sources = %+v, %v", export.SkillSources, err)
	}

	if err := s.DeleteProject(ctx, project.ID); err != nil {
		t.Fatal(err)
	}
	if left, _ := s.ListSkillSources(ctx, ""); len(left) != 0 {
		t.Fatalf("sources left after project delete: %+v", left)
	}
}
