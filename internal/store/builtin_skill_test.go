package store

import (
	"context"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestMigrationV6ToV7AddsBuiltinSkillColumns(t *testing.T) {
	path := t.TempDir() + "/v6.db"
	writeTestSchema(t, path, 6)
	st := migrateSchema(t, path, 7)

	for _, column := range []string{"builtin_key", "builtin_version"} {
		var count int
		if err := st.db.QueryRow(
			`SELECT COUNT(*) FROM pragma_table_info('skill') WHERE name = ?`, column).
			Scan(&count); err != nil {
			t.Fatalf("pragma skill.%s: %v", column, err)
		}
		if count != 1 {
			t.Errorf("skill.%s was not added", column)
		}
	}
	var index int
	if err := st.db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_skill_builtin_key'`).
		Scan(&index); err != nil {
		t.Fatalf("check index: %v", err)
	}
	if index != 1 {
		t.Error("idx_skill_builtin_key was not created")
	}
}

func TestBuiltinSkillFieldsAndProjectUniqueness(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)

	one, err := st.CreateProject(ctx, model.Project{Name: "One", Path: t.TempDir()})
	if err != nil {
		t.Fatalf("CreateProject one: %v", err)
	}
	two, err := st.CreateProject(ctx, model.Project{Name: "Two", Path: t.TempDir()})
	if err != nil {
		t.Fatalf("CreateProject two: %v", err)
	}

	created, err := st.CreateSkill(ctx, model.Skill{
		ProjectID: one.ID, Name: "Delta Agent guide", Instructions: "do it",
		BuiltinKey: "platform-guide", BuiltinVersion: 3,
		Tags: []string{"platform"},
	})
	if err != nil {
		t.Fatalf("CreateSkill builtin: %v", err)
	}
	if created.BuiltinKey != "platform-guide" || created.BuiltinVersion != 3 {
		t.Fatalf("builtin fields = %+v", created)
	}

	got, err := st.GetSkillByBuiltinKey(ctx, one.ID, "platform-guide")
	if err != nil {
		t.Fatalf("GetSkillByBuiltinKey: %v", err)
	}
	if got.ID != created.ID || got.BuiltinKey != "platform-guide" {
		t.Fatalf("fetched builtin = %+v", got)
	}

	// The same key is allowed in another project, but not twice in one.
	if _, err := st.CreateSkill(ctx, model.Skill{
		ProjectID: two.ID, Name: "Delta Agent guide", Instructions: "do it",
		BuiltinKey: "platform-guide", BuiltinVersion: 3,
	}); err != nil {
		t.Fatalf("builtin in second project: %v", err)
	}
	if _, err := st.CreateSkill(ctx, model.Skill{
		ProjectID: one.ID, Name: "Duplicate guide", Instructions: "do it",
		BuiltinKey: "platform-guide", BuiltinVersion: 3,
	}); err == nil {
		t.Fatal("duplicate builtin key in one project was accepted")
	}

	// Editing a built-in keeps its key and version.
	got.Instructions = "edited"
	updated, err := st.UpdateSkill(ctx, *got)
	if err != nil {
		t.Fatalf("UpdateSkill: %v", err)
	}
	if updated.Instructions != "edited" || updated.BuiltinKey != "platform-guide" ||
		updated.BuiltinVersion != 3 {
		t.Fatalf("updated builtin = %+v", updated)
	}
}

func TestMigrationV37ToV38GroupsBuiltinSkills(t *testing.T) {
	ctx := context.Background()
	path := t.TempDir() + "/v37.db"
	raw := openSchema(t, path, 37)
	for _, row := range []struct {
		id, key string
		edited  bool
	}{
		{"skl_task", "platform-task-protocol", false},
		{"skl_pub", "platform-artifacts", false},
		{"skl_html", "artifact-html", true},
		{"skl_mine", "", false},
	} {
		updated := int64(1)
		if row.edited {
			updated = 2
		}
		var key any
		if row.key != "" {
			key = row.key
		}
		if _, err := raw.Exec(`INSERT INTO skill (id, name, created_at, updated_at, builtin_key)
			VALUES (?, ?, 1, ?, ?)`, row.id, row.id, updated, key); err != nil {
			t.Fatalf("insert %s: %v", row.id, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close v37 db: %v", err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open (apply 0038): %v", err)
	}
	defer func() { _ = st.Close() }()

	want := map[string]string{
		"skl_task": "Platform",
		"skl_pub":  "Artifacts",
		"skl_html": "Artifacts",
		"skl_mine": "",
	}
	for id, group := range want {
		skill, err := st.GetSkill(ctx, id)
		if err != nil {
			t.Fatalf("GetSkill %s: %v", id, err)
		}
		if skill.Group != group {
			t.Errorf("%s group = %q, want %q", id, skill.Group, group)
		}
	}
}

func TestSkillGroupIsStoredNormalisedAndSearchable(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "One", Path: t.TempDir()})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	created, err := st.CreateSkill(ctx, model.Skill{
		ProjectID: project.ID, Name: "Review a diff", Group: "  Code   review ",
	})
	if err != nil {
		t.Fatalf("CreateSkill: %v", err)
	}
	if created.Group != "Code review" {
		t.Fatalf("created group = %q", created.Group)
	}

	found, err := st.ListSkills(ctx, SkillFilter{ProjectID: project.ID, Query: "code rev"})
	if err != nil {
		t.Fatalf("ListSkills: %v", err)
	}
	if len(found) != 1 || found[0].ID != created.ID {
		t.Fatalf("search by group = %+v", found)
	}

	created.Group = ""
	updated, err := st.UpdateSkill(ctx, *created)
	if err != nil {
		t.Fatalf("UpdateSkill: %v", err)
	}
	if updated.Group != "" {
		t.Fatalf("cleared group = %q", updated.Group)
	}
}
