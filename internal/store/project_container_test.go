package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

// TestMigration0059ProjectContainerImage checks that projects written before
// the migration take the repository's devcontainer by default, and that the
// image settings round-trip.
func TestMigration0059ProjectContainerImage(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "v58.db")
	raw := openSchema(t, path, 58)
	now := toMillis(time.Now().UTC())
	if _, err := raw.Exec(`INSERT INTO project (id, name, path, description, archived, cleanup_claude_scratchpads, created_at, updated_at)
		VALUES ('prj_old', 'Old', '/repo', '', 0, 1, ?, ?)`, now, now); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := Open(path)
	if err != nil {
		t.Fatalf("Open after migration: %v", err)
	}
	defer st.Close()

	p, err := st.GetProject(ctx, "prj_old")
	if err != nil || p.ContainerImageSource != model.ContainerImageAuto || p.ContainerImage != "" {
		t.Fatalf("migrated project = %+v, %v", p, err)
	}
	p.ContainerImageSource, p.ContainerImage = model.ContainerImageNamed, "golang:1.23"
	p.Modules = map[string]bool{"issues": false}
	if p, err = st.UpdateProject(ctx, *p); err != nil || p.ContainerImageSource != "image" || p.ContainerImage != "golang:1.23" ||
		len(p.Modules) != 1 || p.Modules["issues"] {
		t.Fatalf("updated project = %+v, %v", p, err)
	}
	created, err := st.CreateProject(ctx, model.Project{Name: "New", Path: "/other"})
	if err != nil || created.ContainerImageSource != model.ContainerImageAuto {
		t.Fatalf("created project = %+v, %v", created, err)
	}
}
