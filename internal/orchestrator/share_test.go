package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/transcript"
)

func TestConnectionShareScope(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	atlas := createTestProject(t, o, "Atlas", t.TempDir())
	borg := createTestProject(t, o, "Borg", t.TempDir())

	base := func() ConnectionInput {
		return ConnectionInput{Name: sp("linear"), Kind: sp("api"), Env: map[string]*string{"LINEAR_KEY": sp("lin-value")}}
	}
	for name, mod := range map[string]func(*ConnectionInput){
		"unknown scope":    func(in *ConnectionInput) { in.Scope = sp("some") },
		"no projects":      func(in *ConnectionInput) { in.Scope = sp("projects") },
		"empty projects":   func(in *ConnectionInput) { in.Scope, in.Projects = sp("projects"), &[]string{" "} },
		"unknown project":  func(in *ConnectionInput) { in.Scope, in.Projects = sp("projects"), &[]string{"prj_missing"} },
		"projects for all": func(in *ConnectionInput) { in.Projects = &[]string{atlas.ID} },
	} {
		in := base()
		mod(&in)
		if _, err := o.CreateConnection(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}

	in := base()
	in.Scope, in.Projects = sp("Projects"), &[]string{atlas.ID, atlas.ID}
	c := mustCreateConnection(t, o, in)
	if c.Scope != model.ShareProjects || len(c.Projects) != 1 || c.Projects[0] != atlas.ID {
		t.Fatalf("created scope = %q %v", c.Scope, c.Projects)
	}
	section := func(projectID string) string {
		t.Helper()
		s, err := o.connectionsSection(ctx, projectID, transcript.AgentClaude)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	if !strings.Contains(section(atlas.ID), "linear") || section(borg.ID) != "" || section("") != "" {
		t.Fatalf("limited sections: atlas %q, borg %q, unfiled %q", section(atlas.ID), section(borg.ID), section(""))
	}
	if rc := o.prepareConnections(ctx, model.Task{ID: "tsk_b", ProjectID: borg.ID}, launchRun(transcript.AgentClaude)); len(rc.loaded) != 0 || rc.env["LINEAR_KEY"] != "" {
		t.Fatalf("a project the connection is not shared with loaded it: %+v", rc)
	}
	if rc := o.prepareConnections(ctx, model.Task{ID: "tsk_a", ProjectID: atlas.ID}, launchRun(transcript.AgentClaude)); rc.env["LINEAR_KEY"] != "lin-value" {
		t.Fatalf("the shared project did not load it: %+v", rc)
	}

	// A project the connection is not shared with cannot switch it on; it
	// may record an opt-out, which applies once it is shared.
	if _, err := o.SetProjectConnection(ctx, borg.ID, c.ID, true); !errors.Is(err, ErrConflict) {
		t.Fatalf("opting in outside the scope err = %v, want ErrConflict", err)
	}
	if _, err := o.SetProjectConnection(ctx, borg.ID, c.ID, false); err != nil {
		t.Fatalf("opting out outside the scope: %v", err)
	}
	if _, err := o.SetProjectConnection(ctx, atlas.ID, c.ID, false); err != nil {
		t.Fatal(err)
	}
	if section(atlas.ID) != "" {
		t.Fatal("an opted-out project still gets a connection shared with it")
	}
	if _, err := o.SetProjectConnection(ctx, atlas.ID, c.ID, true); err != nil {
		t.Fatal(err)
	}

	// An edit that leaves scope and projects alone keeps them.
	c, err := o.UpdateConnection(ctx, c.ID, ConnectionInput{Description: sp("Issues")})
	if err != nil || c.Scope != model.ShareProjects || len(c.Projects) != 1 {
		t.Fatalf("description edit = %+v, %v", c, err)
	}
	// Widening to every project reaches borg, minus its opt-out, and unfiled
	// tasks.
	if c, err = o.UpdateConnection(ctx, c.ID, ConnectionInput{Scope: sp("all")}); err != nil || c.Scope != model.ShareAll || len(c.Projects) != 0 {
		t.Fatalf("widened = %+v, %v", c, err)
	}
	if section(borg.ID) != "" || section("") == "" || section(atlas.ID) == "" {
		t.Fatalf("widened sections: atlas %q, borg %q, unfiled %q", section(atlas.ID), section(borg.ID), section(""))
	}
	if _, err := o.SetProjectConnection(ctx, borg.ID, c.ID, true); err != nil || section(borg.ID) == "" {
		t.Fatalf("borg opting in after widening: %v", err)
	}
	if _, err := o.UpdateConnection(ctx, c.ID, ConnectionInput{Projects: &[]string{borg.ID}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("projects without the projects scope err = %v", err)
	}
	if c, err = o.UpdateConnection(ctx, c.ID, ConnectionInput{Scope: sp("projects"), Projects: &[]string{borg.ID}}); err != nil || section(atlas.ID) != "" || section(borg.ID) == "" {
		t.Fatalf("moved to borg = %+v, %v", c, err)
	}

	// The audit trail names the scope and projects, never a value.
	events, err := st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	scoped := 0
	for _, e := range events {
		b, _ := json.Marshal(e.Payload)
		if strings.Contains(string(b), "lin-value") {
			t.Fatalf("timeline carries a value: %s", b)
		}
		if e.Type == "connection.changed" && strings.Contains(string(b), `"scope"`) {
			scoped++
		}
	}
	if scoped != 3 {
		t.Fatalf("connection.changed events with a scope = %d, want 3 (create, widen, move)", scoped)
	}
}

func TestSharedSecrets(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	atlas := createTestProject(t, o, "Atlas", t.TempDir())
	borg := createTestProject(t, o, "Borg", t.TempDir())
	shared := true

	for name, in := range map[string]SecretInput{
		"no projects":      {Shared: &shared, Name: sp("KEY"), Value: sp("v"), Scope: sp("projects")},
		"unknown project":  {Shared: &shared, Name: sp("KEY"), Value: sp("v"), Scope: sp("projects"), Projects: &[]string{"prj_missing"}},
		"bad scope":        {Shared: &shared, Name: sp("KEY"), Value: sp("v"), Scope: sp("everyone")},
		"no value":         {Shared: &shared, Name: sp("KEY")},
		"scope on project": {Name: sp("KEY"), Value: sp("v"), Scope: sp("all")},
	} {
		if _, err := o.CreateSecret(ctx, atlas.ID, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}

	// A shared secret needs no project in the request, and ignores one.
	s, err := o.CreateSecret(ctx, "", SecretInput{
		Shared: &shared, Name: sp("DEPLOY_TOKEN"), Description: sp("Deploys"), Value: sp("shared-value"),
		Scope: sp("projects"), Projects: &[]string{atlas.ID},
	})
	if err != nil {
		t.Fatalf("create shared: %v", err)
	}
	if !s.Shared || s.ProjectID != "" || s.Scope != model.ShareProjects || len(s.Projects) != 1 {
		t.Fatalf("shared view = %+v", s)
	}
	raw, _ := json.Marshal(s)
	if strings.Contains(string(raw), "shared-value") {
		t.Fatalf("view carries the value: %s", raw)
	}
	var dup *DuplicateNameError
	if _, err := o.CreateSecret(ctx, borg.ID, SecretInput{Shared: &shared, Name: sp("deploy_token"), Value: sp("v")}); !errors.As(err, &dup) || !strings.Contains(dup.Message, "shared") {
		t.Fatalf("duplicate shared err = %v", err)
	}
	if _, err := o.UpdateSecret(ctx, s.ID, SecretInput{Shared: new(bool)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unsharing err = %v", err)
	}

	if list, err := o.ListSharedSecrets(ctx); err != nil || len(list) != 1 {
		t.Fatalf("ListSharedSecrets = %+v, %v", list, err)
	}
	if list, err := o.ProjectSecrets(ctx, atlas.ID); err != nil || len(list.Secrets) != 0 || len(list.Shared) != 1 {
		t.Fatalf("atlas secrets = %+v, %v", list, err)
	}
	if list, err := o.ProjectSecrets(ctx, borg.ID); err != nil || len(list.Shared) != 0 {
		t.Fatalf("borg secrets = %+v, %v", list, err)
	}
	if sec, err := o.secretsSection(ctx, atlas.ID, ""); err != nil || !strings.Contains(sec, "- DEPLOY_TOKEN: Deploys") {
		t.Fatalf("atlas section = %q, %v", sec, err)
	}
	if sec, err := o.secretsSection(ctx, borg.ID, ""); err != nil || strings.Contains(sec, "DEPLOY_TOKEN") {
		t.Fatalf("borg section = %q, %v", sec, err)
	}

	const atlasTask, borgTask = "tsk_atlas", "tsk_borg"
	secretTask(t, o, st, atlas.ID, atlasTask, model.TaskRunning)
	secretTask(t, o, st, borg.ID, borgTask, model.TaskRunning)
	if v, err := o.ReadTaskSecret(ctx, Human, atlasTask, "deploy_token"); err != nil || v != "shared-value" {
		t.Fatalf("atlas read = %q, %v", v, err)
	}
	if _, err := o.ReadTaskSecret(ctx, Human, borgTask, "DEPLOY_TOKEN"); !errors.Is(err, ErrNotFound) || !strings.Contains(err.Error(), "ask the human to store it in Delta Agent") {
		t.Fatalf("borg read err = %v, want ErrNotFound that says where to add it", err)
	}
	if got := o.maskerFor(ctx, atlas.ID).Mask("token shared-value"); got != "token [secret DEPLOY_TOKEN]" {
		t.Fatalf("masked = %q", got)
	}

	// A project secret of the same name wins in its project.
	own, err := o.CreateSecret(ctx, atlas.ID, SecretInput{Name: sp("DEPLOY_TOKEN"), Value: sp("own-value")})
	if err != nil {
		t.Fatalf("overriding project secret: %v", err)
	}
	if v, err := o.ReadTaskSecret(ctx, Human, atlasTask, "DEPLOY_TOKEN"); err != nil || v != "own-value" {
		t.Fatalf("overridden read = %q, %v", v, err)
	}
	if access, err := o.TaskSecrets(ctx, atlasTask); err != nil || len(access) != 1 || access[0].ID != own.ID {
		t.Fatalf("overridden task secrets = %+v, %v", access, err)
	}
	if list, err := o.ProjectSecrets(ctx, atlas.ID); err != nil || len(list.Secrets) != 1 || len(list.Shared) != 1 {
		t.Fatalf("atlas list with an override = %+v, %v", list, err)
	}
	// The overridden shared value stays masked: an earlier run could read it.
	if got := o.maskerFor(ctx, atlas.ID).Mask("shared-value own-value"); got != "[secret DEPLOY_TOKEN] [secret DEPLOY_TOKEN]" {
		t.Fatalf("masked with an override = %q", got)
	}
	if err := o.DeleteSecret(ctx, own.ID); err != nil {
		t.Fatal(err)
	}

	// Sharing with every project reaches borg and unfiled tasks too.
	if s, err = o.UpdateSecret(ctx, s.ID, SecretInput{Scope: sp("all")}); err != nil || s.Scope != model.ShareAll || len(s.Projects) != 0 {
		t.Fatalf("widened = %+v, %v", s, err)
	}
	if v, err := o.ReadTaskSecret(ctx, Human, borgTask, "DEPLOY_TOKEN"); err != nil || v != "shared-value" {
		t.Fatalf("borg read after widening = %q, %v", v, err)
	}
	if sec, err := o.secretsSection(ctx, "", ""); err != nil || !strings.Contains(sec, "DEPLOY_TOKEN") ||
		strings.Contains(sec, "Connections page") || !strings.Contains(sec, "Settings → Secrets") {
		t.Fatalf("unfiled section = %q, %v", sec, err)
	}
}

func TestNarrowingSharedSecretRevokesRequests(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	atlas := createTestProject(t, o, "Atlas", t.TempDir())
	borg := createTestProject(t, o, "Borg", t.TempDir())
	shared, ask := true, true
	s, err := o.CreateSecret(ctx, "", SecretInput{
		Shared: &shared, Name: sp("PROD_DB"), Value: sp("db-value"), AlwaysAsk: &ask,
	})
	if err != nil {
		t.Fatal(err)
	}
	const atlasTask, borgTask = "tsk_atlas", "tsk_borg"
	secretTask(t, o, st, atlas.ID, atlasTask, model.TaskRunning)
	secretTask(t, o, st, borg.ID, borgTask, model.TaskRunning)
	now := time.Now().UTC()
	for _, id := range []string{atlasTask, borgTask} {
		if err := st.CreateRun(ctx, model.Run{
			ID: "run_" + id, TaskID: id, Attempt: 1, HerdrSession: "s", AgentKind: "claude",
			Status: model.RunRunning, StartedAt: now, LastActivityAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}
	atlasReq, _, err := o.RequestTaskSecret(ctx, atlasTask, "PROD_DB", "check the migration")
	if err != nil {
		t.Fatal(err)
	}
	borgReq, _, err := o.RequestTaskSecret(ctx, borgTask, "PROD_DB", "check the migration")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.DecideSecretRequest(ctx, borgReq.Request.ID, DecisionApprove); err != nil {
		t.Fatal(err)
	}
	if v, err := o.ReadTaskSecret(ctx, Human, borgTask, "PROD_DB"); err != nil || v != "db-value" {
		t.Fatalf("approved read = %q, %v", v, err)
	}

	if _, err := o.UpdateSecret(ctx, s.ID, SecretInput{Scope: sp("projects"), Projects: &[]string{atlas.ID}}); err != nil {
		t.Fatal(err)
	}
	if got, err := st.GetSecretRequest(ctx, borgReq.Request.ID); err != nil || got.Status != model.SecretRequestRevoked {
		t.Fatalf("borg's approval after narrowing = %+v, %v", got, err)
	}
	if got, err := st.GetSecretRequest(ctx, atlasReq.Request.ID); err != nil || got.Status != model.SecretRequestPending {
		t.Fatalf("atlas's request after narrowing = %+v, %v", got, err)
	}
	if _, err := o.ReadTaskSecret(ctx, Human, borgTask, "PROD_DB"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("borg read after narrowing err = %v", err)
	}
	events, err := st.ListEvents(ctx, borgTask, 0)
	if err != nil {
		t.Fatal(err)
	}
	revoked := false
	for _, e := range events {
		revoked = revoked || e.Type == "secret.revoked"
	}
	if !revoked {
		t.Fatal("no secret.revoked on the timeline of the task that lost the secret")
	}
}
