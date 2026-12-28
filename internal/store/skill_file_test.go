package store

import (
	"context"
	"errors"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestSkillFilesReplaceListAndDelete(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	project, err := s.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	skill, err := s.CreateSkill(ctx, model.Skill{ProjectID: project.ID, Name: "pdf", Instructions: "x"})
	if err != nil {
		t.Fatal(err)
	}
	files := []model.SkillFile{
		{Path: "scripts/fill.py", Executable: true, Data: []byte("print()")},
		{Path: "reference.md", Data: []byte("ref")},
	}
	changed, err := s.ReplaceSkillFiles(ctx, skill.ID, files)
	if err != nil || !changed {
		t.Fatalf("first replace = %v, %v", changed, err)
	}
	if changed, err := s.ReplaceSkillFiles(ctx, skill.ID, files); err != nil || changed {
		t.Fatalf("same set replace = %v, %v; want unchanged", changed, err)
	}
	got, err := s.ListSkillFiles(ctx, skill.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Path != "reference.md" || got[1].Path != "scripts/fill.py" ||
		!got[1].Executable || string(got[1].Data) != "print()" || got[1].Size != 7 || got[1].SHA256 == "" {
		t.Fatalf("files = %+v", got)
	}
	fresh, err := s.GetSkill(ctx, skill.ID)
	if err != nil || fresh.FileCount != 2 {
		t.Fatalf("file count = %d, %v", fresh.FileCount, err)
	}

	changed, err = s.ReplaceSkillFiles(ctx, skill.ID, []model.SkillFile{{Path: "reference.md", Data: []byte("v2")}})
	if err != nil || !changed {
		t.Fatalf("shrinking replace = %v, %v", changed, err)
	}
	if got, _ := s.ListSkillFiles(ctx, skill.ID); len(got) != 1 || string(got[0].Data) != "v2" {
		t.Fatalf("after shrink = %+v", got)
	}
	if _, err := s.ReplaceSkillFiles(ctx, skill.ID, []model.SkillFile{{Path: "a"}, {Path: "a"}}); err == nil {
		t.Fatal("duplicate paths were accepted")
	}

	if err := s.DeleteSkill(ctx, skill.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ListSkillFiles(ctx, skill.ID); len(got) != 0 {
		t.Fatalf("files outlived their skill: %+v", got)
	}

	other, err := s.CreateSkill(ctx, model.Skill{ProjectID: project.ID, Name: "other", Instructions: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplaceSkillFiles(ctx, other.ID, files); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteProject(ctx, project.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.ListSkillFiles(ctx, other.ID); len(got) != 0 {
		t.Fatalf("files outlived their project: %+v", got)
	}
}

func TestSkillFileInfoAndGet(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	project, err := s.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	skill, err := s.CreateSkill(ctx, model.Skill{ProjectID: project.ID, Name: "pdf", Instructions: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.ListSkillFileInfo(ctx, skill.ID); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("empty info = %#v, %v; want a non-nil empty list", got, err)
	}
	if _, err := s.ReplaceSkillFiles(ctx, skill.ID, []model.SkillFile{
		{Path: "scripts/fill.py", Executable: true, Data: []byte("print()")},
		{Path: "reference.md", Data: []byte("ref")},
	}); err != nil {
		t.Fatal(err)
	}

	info, err := s.ListSkillFileInfo(ctx, skill.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(info) != 2 || info[0].Path != "reference.md" || info[1].Path != "scripts/fill.py" ||
		!info[1].Executable || info[1].Size != 7 || info[1].SHA256 == "" {
		t.Fatalf("info = %+v", info)
	}
	for _, f := range info {
		if f.Data != nil {
			t.Fatalf("info for %s carried its bytes", f.Path)
		}
	}

	file, err := s.GetSkillFile(ctx, skill.ID, "scripts/fill.py")
	if err != nil {
		t.Fatal(err)
	}
	if string(file.Data) != "print()" || !file.Executable || file.Size != 7 || file.SHA256 != info[1].SHA256 {
		t.Fatalf("file = %+v", file)
	}
	if _, err := s.GetSkillFile(ctx, skill.ID, "missing.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing file err = %v, want ErrNotFound", err)
	}
	if _, err := s.GetSkillFile(ctx, "skl_other", "reference.md"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other skill err = %v, want ErrNotFound", err)
	}
}
