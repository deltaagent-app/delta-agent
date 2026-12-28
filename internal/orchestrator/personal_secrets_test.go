package orchestrator

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/userauth"
)

// ownedTaskIn stores a running task of projectID that userID briefed, or
// that parentTask's agent created when userID is "".
func ownedTaskIn(t *testing.T, o *Orchestrator, id, projectID, userID, parentTask string) {
	t.Helper()
	now := time.Now().UTC()
	if err := o.st.CreateTask(context.Background(), model.Task{
		ID: id, ProjectID: projectID, Title: id, Prompt: "p", RepoPath: t.TempDir(),
		AgentKind: "claude", Status: model.TaskRunning, CreatedAt: now, UpdatedAt: now,
		CreatedByUserID: userID, CreatedByTaskID: parentTask,
	}); err != nil {
		t.Fatal(err)
	}
}

func asUser(u *model.User) context.Context {
	return model.WithActor(context.Background(), model.Actor{ID: u.ID, Name: u.Username})
}

// The issue's acceptance test for personal secrets: only the owner's tasks
// read one, and no other person lists, changes or reads it, admins and the
// operator token included.
func TestPersonalSecretStaysWithItsOwner(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	t.Cleanup(userauth.SetTestIterations(1000))
	ctx := context.Background()
	p := createTestProject(t, o, "Shop", t.TempDir())
	admin, err := o.CreateUser(ctx, CreateUserInput{Username: "root", Role: userauth.RoleAdmin, Password: "root-password"})
	if err != nil {
		t.Fatal(err)
	}
	ada, err := o.CreateUser(ctx, CreateUserInput{Username: "ada", Role: userauth.RoleOperator, Password: adaPassword})
	if err != nil {
		t.Fatal(err)
	}
	mine, err := o.CreateOwnSecret(ctx, ada.ID, SecretInput{Name: sp("GH_TOKEN"), Description: sp("Ada's GitHub"), Value: sp("ghp_ada_personal")})
	if err != nil {
		t.Fatal(err)
	}
	if !mine.Personal || mine.OwnerUserID != ada.ID || mine.Shared || mine.Scope != model.ShareAll {
		t.Fatalf("created = %+v", mine)
	}
	// The project has its own GH_TOKEN: Ada's tasks get hers instead.
	if _, err := o.CreateSecret(ctx, p.ID, SecretInput{Name: sp("GH_TOKEN"), Value: sp("ghp_team_bot")}); err != nil {
		t.Fatal(err)
	}

	// Nobody else lists or reaches it through the secrets routes.
	if list, err := o.ListOwnSecrets(ctx, ada.ID); err != nil || len(list) != 1 || list[0].ID != mine.ID {
		t.Fatalf("ada's list = %+v, %v", list, err)
	}
	if list, err := o.ListOwnSecrets(ctx, admin.ID); err != nil || len(list) != 0 {
		t.Fatalf("admin's list = %+v, %v", list, err)
	}
	if list, err := o.ListSharedSecrets(ctx); err != nil || len(list) != 0 {
		t.Fatalf("shared list = %+v, %v", list, err)
	}
	if list, err := o.ProjectSecrets(ctx, p.ID); err != nil || len(list.Secrets) != 1 || len(list.Shared) != 0 {
		t.Fatalf("project list = %+v, %v", list, err)
	}
	if _, err := o.GetSecret(ctx, mine.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetSecret: %v", err)
	}
	if _, err := o.UpdateSecret(ctx, mine.ID, SecretInput{Value: sp("stolen")}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateSecret: %v", err)
	}
	if err := o.DeleteSecret(ctx, mine.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteSecret: %v", err)
	}
	if _, err := o.UpdateOwnSecret(ctx, admin.ID, mine.ID, SecretInput{Value: sp("stolen")}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("UpdateOwnSecret by another: %v", err)
	}
	if err := o.DeleteOwnSecret(ctx, admin.ID, mine.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("DeleteOwnSecret by another: %v", err)
	}

	// Ada's task, and a subtask its agent created, read hers.
	ownedTaskIn(t, o, "tsk_ada", p.ID, ada.ID, "")
	ownedTaskIn(t, o, "tsk_ada_sub", p.ID, "", "tsk_ada")
	for _, id := range []string{"tsk_ada", "tsk_ada_sub"} {
		if v, err := o.ReadTaskSecret(ctx, AgentCaller(id), id, "gh_token"); err != nil || v != "ghp_ada_personal" {
			t.Fatalf("%s reads %q, %v", id, v, err)
		}
	}
	access, err := o.TaskSecrets(ctx, "tsk_ada")
	if err != nil || len(access) != 1 || !access[0].Personal || access[0].ID != mine.ID {
		t.Fatalf("ada's task secrets = %+v, %v", access, err)
	}
	section, err := o.secretsSection(ctx, p.ID, ada.ID)
	if err != nil || !strings.Contains(section, "- GH_TOKEN: Ada's GitHub") {
		t.Fatalf("ada's context:\n%s\n%v", section, err)
	}

	// The admin's own task, a scheduled one and an agent-created one under
	// it get the project's.
	ownedTaskIn(t, o, "tsk_root", p.ID, admin.ID, "")
	ownedTaskIn(t, o, "tsk_cron", p.ID, "", "")
	ownedTaskIn(t, o, "tsk_root_sub", p.ID, "", "tsk_root")
	for _, id := range []string{"tsk_root", "tsk_cron", "tsk_root_sub"} {
		if v, err := o.ReadTaskSecret(ctx, AgentCaller(id), id, "GH_TOKEN"); err != nil || v != "ghp_team_bot" {
			t.Fatalf("%s reads %q, %v", id, v, err)
		}
	}
	if section, _ := o.secretsSection(ctx, p.ID, admin.ID); strings.Contains(section, "Ada's GitHub") {
		t.Fatalf("the admin's context lists ada's secret:\n%s", section)
	}

	// A person reading through Ada's task: only Ada.
	var consent *ConsentError
	for name, c := range map[string]context.Context{
		"admin":          asUser(admin),
		"operator token": model.WithActor(ctx, model.Actor{ID: model.ActorOperator, Name: "Operator token"}),
		"no account":     ctx,
	} {
		if _, err := o.ReadTaskSecret(c, Human, "tsk_ada", "GH_TOKEN"); !errors.As(err, &consent) || consent.Code != PersonalSecret {
			t.Fatalf("%s reads ada's secret: %v", name, err)
		}
	}
	if v, err := o.ReadTaskSecret(asUser(ada), Human, "tsk_ada", "GH_TOKEN"); err != nil || v != "ghp_ada_personal" {
		t.Fatalf("ada through her task: %q, %v", v, err)
	}

	// Its value is masked wherever it could show up.
	if got := o.maskerFor(ctx, p.ID).Mask("token ghp_ada_personal"); got != "token [secret GH_TOKEN]" {
		t.Fatalf("masked = %q", got)
	}

	// Deleting the account deletes the secret; her tasks then get the
	// project's.
	if err := o.DeleteUser(ctx, ada.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := o.st.GetSecret(ctx, mine.ID); err == nil {
		t.Fatal("the personal secret outlived its account")
	}
	if v, err := o.ReadTaskSecret(ctx, AgentCaller("tsk_ada"), "tsk_ada", "GH_TOKEN"); err != nil || v != "ghp_team_bot" {
		t.Fatalf("after the account went: %q, %v", v, err)
	}
}

// A personal secret reaches only the projects it lists, never asks first,
// and its name is unique per person.
func TestPersonalSecretRules(t *testing.T) {
	o, _ := newTestOrchestrator(t)
	t.Cleanup(userauth.SetTestIterations(1000))
	ctx := context.Background()
	a := createTestProject(t, o, "Alpha", t.TempDir())
	b := createTestProject(t, o, "Beta", t.TempDir())
	ada, err := o.CreateUser(ctx, CreateUserInput{Username: "ada", Role: userauth.RoleAdmin, Password: adaPassword})
	if err != nil {
		t.Fatal(err)
	}
	bob, err := o.CreateUser(ctx, CreateUserInput{Username: "bob", Role: userauth.RoleOperator, Password: bobPassword})
	if err != nil {
		t.Fatal(err)
	}
	scope := string(model.ShareProjects)
	if _, err := o.CreateOwnSecret(ctx, ada.ID, SecretInput{
		Name: sp("NPM_TOKEN"), Value: sp("npm_ada"), Scope: (*string)(&scope), Projects: &[]string{a.ID},
	}); err != nil {
		t.Fatal(err)
	}
	ownedTaskIn(t, o, "tsk_alpha", a.ID, ada.ID, "")
	ownedTaskIn(t, o, "tsk_beta", b.ID, ada.ID, "")
	if v, err := o.ReadTaskSecret(ctx, AgentCaller("tsk_alpha"), "tsk_alpha", "NPM_TOKEN"); err != nil || v != "npm_ada" {
		t.Fatalf("alpha: %q, %v", v, err)
	}
	if _, err := o.ReadTaskSecret(ctx, AgentCaller("tsk_beta"), "tsk_beta", "NPM_TOKEN"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("beta: %v", err)
	}
	if got := o.maskerFor(ctx, b.ID).Mask("npm_ada"); got != "npm_ada" {
		t.Fatalf("masked in a project it does not reach: %q", got)
	}

	if _, err := o.CreateOwnSecret(ctx, ada.ID, SecretInput{Name: sp("ASKS"), Value: sp("v"), AlwaysAsk: bp(true)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("always_ask: %v", err)
	}
	if _, err := o.CreateOwnSecret(ctx, ada.ID, SecretInput{Name: sp("SHARED"), Value: sp("v"), Shared: bp(true)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("shared: %v", err)
	}
	var dup *DuplicateNameError
	if _, err := o.CreateOwnSecret(ctx, ada.ID, SecretInput{Name: sp("npm_token"), Value: sp("v")}); !errors.As(err, &dup) {
		t.Fatalf("duplicate: %v", err)
	}
	// Another person, and the shared secrets, may use the name.
	if _, err := o.CreateOwnSecret(ctx, bob.ID, SecretInput{Name: sp("NPM_TOKEN"), Value: sp("npm_bob")}); err != nil {
		t.Fatal(err)
	}
	if _, err := o.CreateSecret(ctx, "", SecretInput{Name: sp("NPM_TOKEN"), Value: sp("npm_shared"), Shared: bp(true)}); err != nil {
		t.Fatal(err)
	}
	if v, err := o.ReadTaskSecret(ctx, AgentCaller("tsk_beta"), "tsk_beta", "NPM_TOKEN"); err != nil || v != "npm_shared" {
		t.Fatalf("beta falls back to the shared one: %q, %v", v, err)
	}
	list, err := o.ListOwnSecrets(ctx, ada.ID)
	if err != nil || len(list) != 1 {
		t.Fatalf("ada's list = %+v, %v", list, err)
	}
	if _, err := o.UpdateOwnSecret(ctx, ada.ID, list[0].ID, SecretInput{AlwaysAsk: bp(true)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("update always_ask: %v", err)
	}
	all := string(model.ShareAll)
	if _, err := o.UpdateOwnSecret(ctx, ada.ID, list[0].ID, SecretInput{Scope: &all}); err != nil {
		t.Fatal(err)
	}
	if v, err := o.ReadTaskSecret(ctx, AgentCaller("tsk_beta"), "tsk_beta", "NPM_TOKEN"); err != nil || v != "npm_ada" {
		t.Fatalf("beta after widening: %q, %v", v, err)
	}
	if err := o.DeleteOwnSecret(ctx, ada.ID, list[0].ID); err != nil {
		t.Fatal(err)
	}
}
