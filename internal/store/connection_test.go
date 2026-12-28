package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestConnectionCRUDAndOptOuts(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	c, err := s.CreateConnection(ctx, ConnectionRecord{
		Connection: model.Connection{
			Name: "github", Description: "GitHub MCP", Kind: model.ConnectionMCP,
			Transport: model.TransportStdio, Command: "gh-mcp", Args: []string{"--read-only"},
			Enabled: true, AutoApproveTools: true,
		},
		SealedEnv: "v1:sealed-env",
	})
	if err != nil {
		t.Fatalf("CreateConnection: %v", err)
	}
	if c.ID == "" || c.SealedEnv != "v1:sealed-env" || len(c.Args) != 1 || !c.Enabled || !c.AutoApproveTools {
		t.Fatalf("created = %+v", c)
	}
	if _, err := s.CreateConnection(ctx, ConnectionRecord{Connection: model.Connection{
		Name: "github", Kind: model.ConnectionAPI,
	}}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate name err = %v, want ErrDuplicate", err)
	}

	c.Description = "changed"
	c.Enabled = false
	c.AutoApproveTools = false
	c.Args = nil
	updated, err := s.UpdateConnection(ctx, *c)
	if err != nil {
		t.Fatalf("UpdateConnection: %v", err)
	}
	if updated.Description != "changed" || updated.Enabled || updated.AutoApproveTools || len(updated.Args) != 0 {
		t.Fatalf("updated = %+v", updated)
	}

	other, err := s.CreateConnection(ctx, ConnectionRecord{Connection: model.Connection{
		Name: "stripe", Kind: model.ConnectionAPI, Enabled: true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	other.Name = "github"
	if _, err := s.UpdateConnection(ctx, *other); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("rename onto a taken name err = %v, want ErrDuplicate", err)
	}

	list, err := s.ListConnections(ctx)
	if err != nil || len(list) != 2 || list[0].Name != "github" || list[1].Name != "stripe" {
		t.Fatalf("ListConnections = %+v, %v", list, err)
	}

	for _, step := range []struct {
		project string
		out     bool
	}{{"prj_a", true}, {"prj_a", true}, {"prj_b", true}, {"prj_b", false}, {"prj_c", false}} {
		if err := s.SetConnectionOptOut(ctx, step.project, c.ID, step.out); err != nil {
			t.Fatalf("SetConnectionOptOut(%s, %v): %v", step.project, step.out, err)
		}
	}
	opt, err := s.ConnectionOptOuts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := opt[c.ID]; len(got) != 1 || got[0] != "prj_a" {
		t.Fatalf("opt-outs = %v, want [prj_a]", got)
	}

	if err := s.DeleteConnection(ctx, c.ID); err != nil {
		t.Fatalf("DeleteConnection: %v", err)
	}
	if _, err := s.GetConnection(ctx, c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("get deleted err = %v", err)
	}
	if err := s.DeleteConnection(ctx, c.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("delete twice err = %v", err)
	}
	if opt, err = s.ConnectionOptOuts(ctx); err != nil || len(opt) != 0 {
		t.Fatalf("opt-outs after delete = %v, %v", opt, err)
	}
}

func TestSecretsAndConsentRequests(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	project, err := s.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateSecret(ctx, SecretRecord{Secret: model.Secret{Name: "X"}, SealedValue: "v"}); err == nil {
		t.Fatal("a secret without a project was stored")
	}
	sec, err := s.CreateSecret(ctx, SecretRecord{
		Secret:      model.Secret{ProjectID: project.ID, Name: "STRIPE_KEY", Description: "test mode", AlwaysAsk: true},
		SealedValue: "v1:sealed",
	})
	if err != nil {
		t.Fatalf("CreateSecret: %v", err)
	}
	if !sec.AlwaysAsk || sec.SealedValue != "v1:sealed" || sec.Value != "" {
		t.Fatalf("created = %+v", sec)
	}
	if _, err := s.CreateSecret(ctx, SecretRecord{
		Secret: model.Secret{ProjectID: project.ID, Name: "stripe_key"}, SealedValue: "v",
	}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("case-insensitive duplicate err = %v", err)
	}
	byName, err := s.GetSecretByName(ctx, project.ID, "Stripe_Key")
	if err != nil || byName.ID != sec.ID {
		t.Fatalf("GetSecretByName = %+v, %v", byName, err)
	}
	if _, err := s.GetSecretByName(ctx, "prj_other", "STRIPE_KEY"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("other project lookup err = %v", err)
	}

	mustCreateTask(t, s, "tsk_a", t.TempDir(), model.TaskDone, time.Now())
	if latest, err := s.LatestSecretRequest(ctx, "tsk_a", sec.ID); err != nil || latest != nil {
		t.Fatalf("latest before asking = %+v, %v", latest, err)
	}
	first, err := s.CreateSecretRequest(ctx, model.SecretRequest{
		ProjectID: project.ID, TaskID: "tsk_a", SecretID: sec.ID, SecretName: sec.Name, Reason: "charge",
	})
	if err != nil {
		t.Fatal(err)
	}
	if first.Status != model.SecretRequestPending || first.DecidedAt != nil {
		t.Fatalf("new request = %+v", first)
	}
	counts, err := s.PendingSecretRequestCounts(ctx)
	if err != nil || counts["tsk_a"] != 1 {
		t.Fatalf("pending counts = %v, %v", counts, err)
	}
	if counts, err = s.PendingSecretRequestCounts(ctx, "tsk_other"); err != nil || len(counts) != 0 {
		t.Fatalf("filtered counts = %v, %v", counts, err)
	}

	ok, err := s.DecideSecretRequest(ctx, first.ID, model.SecretRequestApproved, model.SecretRequestPending)
	if err != nil || !ok {
		t.Fatalf("approve = %v, %v", ok, err)
	}
	if ok, err = s.DecideSecretRequest(ctx, first.ID, model.SecretRequestDenied, model.SecretRequestPending); err != nil || ok {
		t.Fatalf("second decision won = %v, %v", ok, err)
	}
	got, err := s.GetSecretRequest(ctx, first.ID)
	if err != nil || got.Status != model.SecretRequestApproved || got.DecidedAt == nil {
		t.Fatalf("decided = %+v, %v", got, err)
	}

	time.Sleep(2 * time.Millisecond)
	second, err := s.CreateSecretRequest(ctx, model.SecretRequest{
		ProjectID: project.ID, TaskID: "tsk_a", SecretID: sec.ID, SecretName: sec.Name, Reason: "again",
	})
	if err != nil {
		t.Fatal(err)
	}
	latest, err := s.LatestSecretRequest(ctx, "tsk_a", sec.ID)
	if err != nil || latest.ID != second.ID {
		t.Fatalf("latest = %+v, %v; want %s", latest, err, second.ID)
	}
	all, err := s.ListTaskSecretRequests(ctx, "tsk_a")
	if err != nil || len(all) != 2 || all[0].ID != second.ID {
		t.Fatalf("task requests = %+v, %v", all, err)
	}
	open, err := s.ListOpenSecretRequests(ctx, sec.ID)
	if err != nil || len(open) != 2 {
		t.Fatalf("open requests = %+v, %v", open, err)
	}

	// Deleting the secret closes its open requests and keeps them as history.
	if err := s.DeleteSecret(ctx, sec.ID); err != nil {
		t.Fatalf("DeleteSecret: %v", err)
	}
	all, err = s.ListTaskSecretRequests(ctx, "tsk_a")
	if err != nil || len(all) != 2 {
		t.Fatalf("requests after delete = %+v, %v", all, err)
	}
	for _, r := range all {
		if r.Status != model.SecretRequestRevoked {
			t.Fatalf("request %s status = %s, want revoked", r.ID, r.Status)
		}
	}

	// Deleting the task deletes its requests.
	if _, err := s.DeleteTask(ctx, "tsk_a"); err != nil {
		t.Fatalf("DeleteTask: %v", err)
	}
	if all, err = s.ListTaskSecretRequests(ctx, "tsk_a"); err != nil || len(all) != 0 {
		t.Fatalf("requests after task delete = %+v, %v", all, err)
	}
}

func TestDeleteProjectRemovesSecretsAndOptOuts(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	project, err := s.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := s.CreateConnection(ctx, ConnectionRecord{Connection: model.Connection{
		Name: "linear", Kind: model.ConnectionAPI, Enabled: true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetConnectionOptOut(ctx, project.ID, conn.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateSecret(ctx, SecretRecord{
		Secret: model.Secret{ProjectID: project.ID, Name: "TOKEN"}, SealedValue: "v",
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteProject(ctx, project.ID); err != nil {
		t.Fatalf("DeleteProject: %v", err)
	}
	if secrets, err := s.ListSecrets(ctx, project.ID); err != nil || len(secrets) != 0 {
		t.Fatalf("secrets after project delete = %+v, %v", secrets, err)
	}
	if opt, err := s.ConnectionOptOuts(ctx); err != nil || len(opt) != 0 {
		t.Fatalf("opt-outs after project delete = %v, %v", opt, err)
	}
	if _, err := s.GetConnection(ctx, conn.ID); err != nil {
		t.Fatalf("the instance-wide connection went with the project: %v", err)
	}
}

func TestConnectionShareScope(t *testing.T) {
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

	open, err := s.CreateConnection(ctx, ConnectionRecord{Connection: model.Connection{
		Name: "everywhere", Kind: model.ConnectionAPI, Enabled: true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if open.Scope != model.ShareAll || open.Projects == nil || len(open.Projects) != 0 {
		t.Fatalf("default scope = %q %v, want all and an empty list", open.Scope, open.Projects)
	}

	c, err := s.CreateConnection(ctx, ConnectionRecord{Connection: model.Connection{
		Name: "limited", Kind: model.ConnectionAPI, Enabled: true,
		Scope: model.ShareProjects, Projects: []string{borg.ID, atlas.ID, atlas.ID},
	}})
	if err != nil {
		t.Fatalf("CreateConnection: %v", err)
	}
	if c.Scope != model.ShareProjects || len(c.Projects) != 2 {
		t.Fatalf("created scope = %q %v", c.Scope, c.Projects)
	}
	list, err := s.ListConnections(ctx)
	if err != nil || len(list) != 2 || list[1].Name != "limited" || len(list[1].Projects) != 2 {
		t.Fatalf("ListConnections = %+v, %v", list, err)
	}

	c.Projects = []string{atlas.ID}
	if c, err = s.UpdateConnection(ctx, *c); err != nil || len(c.Projects) != 1 || c.Projects[0] != atlas.ID {
		t.Fatalf("narrowed = %+v, %v", c, err)
	}
	// Deleting a project takes it off every list.
	if err := s.DeleteProject(ctx, atlas.ID); err != nil {
		t.Fatal(err)
	}
	if c, err = s.GetConnection(ctx, c.ID); err != nil || c.Scope != model.ShareProjects || len(c.Projects) != 0 {
		t.Fatalf("after project delete = %+v, %v", c, err)
	}

	// Back to all clears the list for good.
	c.Projects = []string{borg.ID}
	if c, err = s.UpdateConnection(ctx, *c); err != nil || len(c.Projects) != 1 {
		t.Fatalf("re-limited = %+v, %v", c, err)
	}
	c.Scope = model.ShareAll
	if c, err = s.UpdateConnection(ctx, *c); err != nil || c.Scope != model.ShareAll || len(c.Projects) != 0 {
		t.Fatalf("widened = %+v, %v", c, err)
	}
	c.Scope = model.ShareProjects
	c.Projects = nil
	if c, err = s.UpdateConnection(ctx, *c); err != nil || len(c.Projects) != 0 {
		t.Fatalf("a widened list came back: %+v, %v", c, err)
	}

	c.Projects = []string{borg.ID}
	if _, err = s.UpdateConnection(ctx, *c); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteConnection(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM connection_project`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("connection_project rows after delete = %d, %v", rows, err)
	}
}

func TestSharedSecrets(t *testing.T) {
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

	if _, err := s.CreateSecret(ctx, SecretRecord{
		Secret: model.Secret{Shared: true, ProjectID: atlas.ID, Name: "BOTH"}, SealedValue: "v",
	}); err == nil {
		t.Fatal("a secret both shared and of a project was stored")
	}
	if _, err := s.CreateSecret(ctx, SecretRecord{
		Secret: model.Secret{Name: "NEITHER"}, SealedValue: "v",
	}); err == nil {
		t.Fatal("a secret of no project and not shared was stored")
	}

	shared, err := s.CreateSecret(ctx, SecretRecord{
		Secret: model.Secret{
			Shared: true, Name: "DEPLOY_TOKEN",
			Scope: model.ShareProjects, Projects: []string{atlas.ID},
		},
		SealedValue: "v1:sealed",
	})
	if err != nil {
		t.Fatalf("create shared: %v", err)
	}
	if !shared.Shared || shared.ProjectID != "" || shared.Scope != model.ShareProjects ||
		len(shared.Projects) != 1 || shared.Projects[0] != atlas.ID {
		t.Fatalf("shared = %+v", shared)
	}
	if _, err := s.CreateSecret(ctx, SecretRecord{
		Secret: model.Secret{Shared: true, Name: "deploy_token"}, SealedValue: "v",
	}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate shared name err = %v", err)
	}
	// A project may use the name of a shared secret: its own wins there.
	own, err := s.CreateSecret(ctx, SecretRecord{
		Secret: model.Secret{ProjectID: atlas.ID, Name: "DEPLOY_TOKEN"}, SealedValue: "v1:own",
	})
	if err != nil {
		t.Fatalf("project secret named like a shared one: %v", err)
	}
	if own.Shared || own.Scope != "" || own.Projects != nil {
		t.Fatalf("project secret = %+v", own)
	}
	if list, err := s.ListSecrets(ctx, atlas.ID); err != nil || len(list) != 1 || list[0].ID != own.ID {
		t.Fatalf("project list = %+v, %v", list, err)
	}
	if list, err := s.ListSecrets(ctx, ""); err != nil || len(list) != 1 || list[0].ID != shared.ID {
		t.Fatalf("shared list = %+v, %v", list, err)
	}
	if byName, err := s.GetSecretByName(ctx, "", "deploy_token"); err != nil || byName.ID != shared.ID || len(byName.Projects) != 1 {
		t.Fatalf("shared by name = %+v, %v", byName, err)
	}

	reach := func(projectID string) int {
		t.Helper()
		got, err := s.SharedSecretsFor(ctx, projectID)
		if err != nil {
			t.Fatal(err)
		}
		return len(got)
	}
	if reach(atlas.ID) != 1 || reach(borg.ID) != 0 || reach("") != 0 {
		t.Fatalf("limited reach: atlas %d, borg %d, unfiled %d", reach(atlas.ID), reach(borg.ID), reach(""))
	}

	shared.Scope = model.ShareAll
	shared.Description = "every project"
	updated, err := s.UpdateSecret(ctx, *shared)
	if err != nil || updated.Scope != model.ShareAll || len(updated.Projects) != 0 || updated.SealedValue != "v1:sealed" {
		t.Fatalf("widened = %+v, %v", updated, err)
	}
	if reach(atlas.ID) != 1 || reach(borg.ID) != 1 || reach("") != 1 {
		t.Fatalf("shared with all: atlas %d, borg %d, unfiled %d", reach(atlas.ID), reach(borg.ID), reach(""))
	}

	// project_id is immutable: an update cannot turn one kind into the other.
	flipped := *updated
	flipped.Shared, flipped.ProjectID = false, borg.ID
	if _, err := s.UpdateSecret(ctx, flipped); !errors.Is(err, ErrNotFound) {
		t.Fatalf("moving a shared secret into a project err = %v", err)
	}

	updated.Scope, updated.Projects = model.ShareProjects, []string{borg.ID}
	if _, err := s.UpdateSecret(ctx, *updated); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteProject(ctx, atlas.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetSecret(ctx, shared.ID); err != nil {
		t.Fatalf("the shared secret went with a project: %v", err)
	}
	if err := s.DeleteSecret(ctx, shared.ID); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM secret_project`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("secret_project rows after delete = %d, %v", rows, err)
	}
}
