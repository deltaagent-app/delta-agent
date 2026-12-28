package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestProjectMembership(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	atlas, err := s.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	borealis, err := s.CreateProject(ctx, model.Project{Name: "Borealis", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}

	// A record built without LimitProjects keeps every project, as every
	// account did before membership.
	ada, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "ada", Role: "admin"}})
	if err != nil {
		t.Fatal(err)
	}
	if !ada.AllProjects || len(ada.Projects) != 0 {
		t.Fatalf("ada = %+v", ada.User)
	}

	bob, err := s.CreateUser(ctx, UserRecord{
		User: model.User{Username: "bob", Role: "operator", Projects: []model.ProjectGrant{
			{ProjectID: borealis.ID, Role: "viewer"}, {ProjectID: atlas.ID, Role: "operator"},
		}},
		LimitProjects: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []model.ProjectGrant{{ProjectID: atlas.ID, Role: "operator"}, {ProjectID: borealis.ID, Role: "viewer"}}
	if bob.AllProjects || !slices.Equal(bob.Projects, want) {
		t.Fatalf("bob = %+v, want grants %v by project name", bob.User, want)
	}

	// Every read of the account carries its grants: by id, by name, the
	// list, and a session's.
	if got, _ := s.GetUserByUsername(ctx, "bob"); got == nil || !slices.Equal(got.Projects, want) {
		t.Fatalf("by username = %+v", got)
	}
	list, err := s.ListUsers(ctx)
	if err != nil || len(list) != 2 || !slices.Equal(list[1].Projects, want) || len(list[0].Projects) != 0 {
		t.Fatalf("list = %+v, %v", list, err)
	}
	if err := s.CreateSession(ctx, bob.ID, "hash-bob", "test", "password", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got, _, err := s.SessionUser(ctx, "hash-bob", time.Now()); err != nil || got.AllProjects || !slices.Equal(got.Projects, want) {
		t.Fatalf("session user = %+v, %v", got, err)
	}

	// A project granted twice is refused, and nothing changes.
	twice := []model.ProjectGrant{{ProjectID: atlas.ID, Role: "viewer"}, {ProjectID: atlas.ID, Role: "operator"}}
	if _, err := s.UpdateUser(ctx, bob.ID, UserChange{Projects: &twice}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("a project twice: %v", err)
	}
	if got, _ := s.GetUser(ctx, bob.ID); !slices.Equal(got.Projects, want) {
		t.Fatalf("after a refused change = %+v", got.Projects)
	}

	// A viewer account is a viewer in every project it reaches.
	viewer := "viewer"
	got, err := s.UpdateUser(ctx, bob.ID, UserChange{Role: &viewer})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.Projects, []model.ProjectGrant{{ProjectID: atlas.ID, Role: "viewer"}, {ProjectID: borealis.ID, Role: "viewer"}}) {
		t.Fatalf("demoted grants = %+v", got.Projects)
	}

	// Deleting a project removes its grants.
	if err := s.DeleteProject(ctx, borealis.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetUser(ctx, bob.ID); !slices.Equal(got.Projects, []model.ProjectGrant{{ProjectID: atlas.ID, Role: "viewer"}}) {
		t.Fatalf("after deleting Borealis = %+v", got.Projects)
	}

	// Every project again drops the grants; limiting again starts empty.
	yes, no := true, false
	if got, err := s.UpdateUser(ctx, bob.ID, UserChange{AllProjects: &yes}); err != nil || !got.AllProjects || len(got.Projects) != 0 {
		t.Fatalf("every project = %+v, %v", got, err)
	}
	if got, err := s.UpdateUser(ctx, bob.ID, UserChange{AllProjects: &no}); err != nil || got.AllProjects || len(got.Projects) != 0 {
		t.Fatalf("limited again = %+v, %v", got, err)
	}

	// Deleting the account removes its grants.
	grant := []model.ProjectGrant{{ProjectID: atlas.ID, Role: "viewer"}}
	if _, err := s.UpdateUser(ctx, bob.ID, UserChange{Projects: &grant}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUser(ctx, bob.ID); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM project_member`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("grants left = %d, %v", left, err)
	}
}

func TestRowProject(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	project, err := s.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	art, err := s.CreateArtifact(ctx, model.Artifact{ProjectID: project.ID, Key: "plan", Type: "doc", Title: "Plan", HTML: "<p>x</p>"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.RowProject(ctx, "artifact", art.ID); err != nil || got != project.ID {
		t.Fatalf("artifact project = %q, %v", got, err)
	}
	if _, err := s.RowProject(ctx, "artifact", "art_missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a missing row: %v", err)
	}
	if _, err := s.RowProject(ctx, "app_user", "x"); err == nil {
		t.Fatal("a table outside the list was read")
	}
}
