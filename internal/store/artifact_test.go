package store

import (
	"context"
	"errors"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestArtifactCRUDAndSummary(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}

	a, err := st.CreateArtifact(ctx, model.Artifact{
		ProjectID: project.ID, TaskID: "tsk_1", RunID: "run_1",
		Key: "release-plan", Type: model.ArtifactTypeDoc,
		Title: "Release plan", Description: "The 1.4 cut",
		HTML: "<html><body>plan</body></html>", CreatedBy: model.ArtifactByAgent,
	})
	if err != nil {
		t.Fatalf("CreateArtifact: %v", err)
	}
	if a.ID == "" || a.Version != 1 || a.CreatedBy != model.ArtifactByAgent {
		t.Fatalf("created = %+v", a)
	}
	got, err := st.GetArtifact(ctx, a.ID)
	if err != nil || got.HTML != a.HTML || got.Key != "release-plan" {
		t.Fatalf("GetArtifact = %+v, %v", got, err)
	}
	byKey, err := st.GetArtifactByKey(ctx, "tsk_1", "release-plan")
	if err != nil || byKey.ID != a.ID {
		t.Fatalf("GetArtifactByKey = %+v, %v", byKey, err)
	}

	list, err := st.ListArtifacts(ctx, ArtifactFilter{ProjectID: project.ID, Type: model.ArtifactTypeDoc, Query: "release"})
	if err != nil {
		t.Fatalf("ListArtifacts: %v", err)
	}
	if len(list) != 1 || list[0].ID != a.ID || list[0].SizeBytes != len(a.HTML) {
		t.Fatalf("summary = %+v", list)
	}
	if list, err := st.ListArtifacts(ctx, ArtifactFilter{Type: model.ArtifactTypeSlides}); err != nil || len(list) != 0 {
		t.Fatalf("type filter = %+v, %v", list, err)
	}

	got.Title = "Release plan v2"
	got.HTML = "<html><body>plan v2</body></html>"
	got.Version = 2
	updated, err := st.UpdateArtifact(ctx, *got)
	if err != nil {
		t.Fatalf("UpdateArtifact: %v", err)
	}
	if updated.Version != 2 || updated.Title != "Release plan v2" || updated.HTML != got.HTML {
		t.Fatalf("updated = %+v", updated)
	}

	// The same key is unique per task.
	if _, err := st.CreateArtifact(ctx, model.Artifact{
		TaskID: "tsk_1", Key: "release-plan", Type: "html", Title: "Dup",
		HTML: "<html></html>",
	}); err == nil {
		t.Fatal("duplicate keyed artifact was accepted")
	}

	if err := st.DeleteArtifact(ctx, a.ID); err != nil {
		t.Fatalf("DeleteArtifact: %v", err)
	}
	if _, err := st.GetArtifact(ctx, a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted artifact = %v", err)
	}
}

func TestDeleteProjectRemovesArtifacts(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a, err := st.CreateArtifact(ctx, model.Artifact{
		ProjectID: project.ID, Type: "html", Title: "Page", HTML: "<html></html>",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteProject(ctx, project.ID); err != nil {
		t.Fatalf("DeleteProject: %v", err)
	}
	if _, err := st.GetArtifact(ctx, a.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("artifact survived project delete: %v", err)
	}
}

func TestMigrationV7ToV8AddsArtifactSchema(t *testing.T) {
	path := t.TempDir() + "/v7.db"
	writeTestSchema(t, path, 7)
	st := migrateSchema(t, path, 8)

	var table int
	if err := st.db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'artifact'`).
		Scan(&table); err != nil {
		t.Fatalf("check artifact table: %v", err)
	}
	if table != 1 {
		t.Fatal("artifact table was not created")
	}
	for _, column := range []string{"project_id", "task_id", "artifact_key", "html", "version"} {
		var count int
		if err := st.db.QueryRow(
			`SELECT COUNT(*) FROM pragma_table_info('artifact') WHERE name = ?`, column).
			Scan(&count); err != nil {
			t.Fatalf("pragma artifact.%s: %v", column, err)
		}
		if count != 1 {
			t.Errorf("artifact.%s was not added", column)
		}
	}
}

func TestImageArtifactKeepsBytesAndSize(t *testing.T) {
	ctx := context.Background()
	st := newTestStore(t)
	project, err := st.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	data := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR-and-more")
	a, err := st.CreateArtifact(ctx, model.Artifact{
		ProjectID: project.ID, Type: model.ArtifactTypeImage, Title: "Shot",
		MIME: "image/png", Data: data,
	})
	if err != nil {
		t.Fatalf("CreateArtifact: %v", err)
	}
	if a.MIME != "image/png" || string(a.Data) != string(data) || a.HTML != "" || a.SizeBytes != len(data) {
		t.Fatalf("created = %+v", a)
	}
	list, err := st.ListArtifacts(ctx, ArtifactFilter{ProjectID: project.ID})
	if err != nil || len(list) != 1 || list[0].MIME != "image/png" || list[0].SizeBytes != len(data) {
		t.Fatalf("summary = %+v, %v", list, err)
	}

	// Turning it into a page clears the bytes.
	a.Type, a.HTML, a.MIME, a.Data, a.Version = model.ArtifactTypeHTML, "<html>p</html>", "", nil, 2
	page, err := st.UpdateArtifact(ctx, *a)
	if err != nil {
		t.Fatalf("UpdateArtifact: %v", err)
	}
	if page.MIME != "" || page.Data != nil || page.SizeBytes != len("<html>p</html>") {
		t.Fatalf("page = %+v", page)
	}
	if _, err := st.CreateArtifact(ctx, model.Artifact{ProjectID: project.ID, Type: model.ArtifactTypeImage, Title: "Empty"}); err == nil {
		t.Fatal("artifact without html or bytes was accepted")
	}

	// The export carries the bytes.
	a.Type, a.HTML, a.MIME, a.Data, a.Version = model.ArtifactTypeImage, "", "image/png", data, 3
	if _, err := st.UpdateArtifact(ctx, *a); err != nil {
		t.Fatal(err)
	}
	exp, err := st.Export(ctx)
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if len(exp.Artifacts) != 1 || string(exp.Artifacts[0].ImageData) != string(data) {
		t.Fatalf("export artifacts = %+v", exp.Artifacts)
	}
}
