package store

import (
	"context"
	"errors"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
)

func TestRegistryLogins(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	atlas, err := s.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	borg, err := s.CreateProject(ctx, model.Project{Name: "Borg", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}

	ghcr, err := s.CreateRegistryLogin(ctx, RegistryLoginRecord{
		RegistryLogin:  model.RegistryLogin{Registry: "ghcr.io", Username: "robot"},
		SealedPassword: "sealed-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if ghcr.ID == "" || ghcr.Scope != model.ShareAll || ghcr.Projects == nil || len(ghcr.Projects) != 0 ||
		ghcr.SealedPassword != "sealed-1" || ghcr.CreatedAt.IsZero() {
		t.Fatalf("created = %+v", ghcr)
	}
	if _, err := s.CreateRegistryLogin(ctx, RegistryLoginRecord{
		RegistryLogin: model.RegistryLogin{Registry: "ghcr.io", Username: "other"}, SealedPassword: "x",
	}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("a second login for ghcr.io: %v", err)
	}
	lab, err := s.CreateRegistryLogin(ctx, RegistryLoginRecord{
		RegistryLogin: model.RegistryLogin{
			Registry: "registry.example.com:5000", Username: "ci",
			Scope: model.ShareProjects, Projects: []string{borg.ID, atlas.ID},
		},
		SealedPassword: "sealed-2",
	})
	if err != nil || len(lab.Projects) != 2 {
		t.Fatalf("limited = %+v, %v", lab, err)
	}

	list, err := s.ListRegistryLogins(ctx)
	if err != nil || len(list) != 2 || list[0].Registry != "ghcr.io" || len(list[1].Projects) != 2 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	got, err := s.GetRegistryLoginFor(ctx, "registry.example.com:5000")
	if err != nil || got.ID != lab.ID || got.SealedPassword != "sealed-2" {
		t.Fatalf("by registry = %+v, %v", got, err)
	}
	if _, err := s.GetRegistryLoginFor(ctx, "quay.io"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown registry: %v", err)
	}

	// Moving onto a registry that has a login is a duplicate.
	lab.Registry = "ghcr.io"
	if _, err := s.UpdateRegistryLogin(ctx, *lab); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("renamed onto ghcr.io: %v", err)
	}
	lab.Registry, lab.Username, lab.SealedPassword, lab.Projects = "registry.example.com:5000", "ci2", "sealed-3", []string{atlas.ID}
	if lab, err = s.UpdateRegistryLogin(ctx, *lab); err != nil || lab.Username != "ci2" ||
		lab.SealedPassword != "sealed-3" || len(lab.Projects) != 1 {
		t.Fatalf("updated = %+v, %v", lab, err)
	}

	// Deleting a project takes it off the list.
	if err := s.DeleteProject(ctx, atlas.ID); err != nil {
		t.Fatal(err)
	}
	if lab, err = s.GetRegistryLogin(ctx, lab.ID); err != nil || lab.Scope != model.ShareProjects || len(lab.Projects) != 0 {
		t.Fatalf("after project delete = %+v, %v", lab, err)
	}

	lab.Projects = []string{borg.ID}
	if _, err := s.UpdateRegistryLogin(ctx, *lab); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRegistryLogin(ctx, lab.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteRegistryLogin(ctx, lab.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted twice: %v", err)
	}
	var rows int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM registry_login_project`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("registry_login_project rows after delete = %d, %v", rows, err)
	}
}
