package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/secretbox"
)

const registryPassword1 = "ghp_RegistryLoginPassword0123456789"

func TestRegistryLoginsSealedAndWriteOnly(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()

	l, err := o.CreateRegistryLogin(ctx, RegistryLoginInput{
		Registry: sp(" https://GHCR.io/ "), Username: sp(" robot "), Password: sp(registryPassword1 + "\n"),
	})
	if err != nil {
		t.Fatalf("CreateRegistryLogin: %v", err)
	}
	if l.Registry != "ghcr.io" || l.Username != "robot" || l.Scope != model.ShareAll || l.Projects == nil || l.Unreadable || l.Locked {
		t.Fatalf("created = %+v", l)
	}
	raw, _ := json.Marshal(l)
	if strings.Contains(string(raw), registryPassword1) || strings.Contains(string(raw), "password") {
		t.Fatalf("the login's JSON carries its password: %s", raw)
	}
	rec, err := st.GetRegistryLogin(ctx, l.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(rec.SealedPassword, "v1:") || strings.Contains(rec.SealedPassword, registryPassword1) {
		t.Fatalf("stored password is not sealed: %q", rec.SealedPassword)
	}

	// An edit without a password keeps the stored one.
	l, err = o.UpdateRegistryLogin(ctx, l.ID, RegistryLoginInput{Username: sp("robot2")})
	if err != nil || l.Username != "robot2" {
		t.Fatalf("update = %+v, %v", l, err)
	}
	if after, _ := st.GetRegistryLogin(ctx, l.ID); after.SealedPassword != rec.SealedPassword {
		t.Fatal("an edit without a password changed it")
	}
	got, err := o.registryLoginsFor("")(ctx, "ghcr.io")
	if err != nil || got == nil || got.Username != "robot2" || got.Password != registryPassword1 {
		t.Fatalf("opened = %v, %v", got, err)
	}
	if _, err := o.UpdateRegistryLogin(ctx, l.ID, RegistryLoginInput{Password: sp("new-password")}); err != nil {
		t.Fatal(err)
	}
	if got, _ := o.registryLoginsFor("")(ctx, "GHCR.IO"); got == nil || got.Password != "new-password" {
		t.Fatalf("after a new password = %v", got)
	}

	// Invalid input.
	for name, in := range map[string]RegistryLoginInput{
		"no registry":    {Username: sp("u"), Password: sp("p")},
		"http":           {Registry: sp("http://registry.example.com"), Username: sp("u"), Password: sp("p")},
		"a path":         {Registry: sp("ghcr.io/acme"), Username: sp("u"), Password: sp("p")},
		"no dot or port": {Registry: sp("registry"), Username: sp("u"), Password: sp("p")},
		"no username":    {Registry: sp("quay.io"), Password: sp("p")},
		"a colon":        {Registry: sp("quay.io"), Username: sp("a:b"), Password: sp("p")},
		"no password":    {Registry: sp("quay.io"), Username: sp("u")},
		"blank password": {Registry: sp("quay.io"), Username: sp("u"), Password: sp("  ")},
		"long password":  {Registry: sp("quay.io"), Username: sp("u"), Password: sp(strings.Repeat("x", maxRegistryPassword+1))},
		"unknown scope":  {Registry: sp("quay.io"), Username: sp("u"), Password: sp("p"), Scope: sp("some")},
		"no projects":    {Registry: sp("quay.io"), Username: sp("u"), Password: sp("p"), Scope: sp("projects")},
	} {
		if _, err := o.CreateRegistryLogin(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	var dup *DuplicateNameError
	if _, err := o.CreateRegistryLogin(ctx, RegistryLoginInput{
		Registry: sp("ghcr.io"), Username: sp("u"), Password: sp("p"),
	}); !errors.As(err, &dup) {
		t.Errorf("a second login for ghcr.io: %v", err)
	}

	if err := o.DeleteRegistryLogin(ctx, l.ID); err != nil {
		t.Fatal(err)
	}
	if err := o.DeleteRegistryLogin(ctx, l.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted twice: %v", err)
	}
	if got, err := o.registryLoginsFor("")(ctx, "ghcr.io"); got != nil || err != nil {
		t.Fatalf("a deleted login = %v, %v", got, err)
	}

	// The timeline says what changed, never the password.
	events, err := st.ListEvents(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, e := range events {
		b, _ := json.Marshal(e.Payload)
		if strings.Contains(string(b), registryPassword1) || strings.Contains(string(b), "new-password") {
			t.Fatalf("timeline carries a password: %s %s", e.Type, b)
		}
		if e.Type == "registry_login.changed" {
			seen++
		}
	}
	if seen != 4 {
		t.Fatalf("registry_login.changed events = %d, want 4", seen)
	}
}

// A login reaches the projects it is shared with; an image build of
// another project (or of the instance's image) is not given it.
func TestRegistryLoginsForReachesItsProjects(t *testing.T) {
	o, st := newTestOrchestrator(t)
	ctx := context.Background()
	atlas, err := st.CreateProject(ctx, model.Project{Name: "Atlas", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	borg, err := st.CreateProject(ctx, model.Project{Name: "Borg", Path: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	l, err := o.CreateRegistryLogin(ctx, RegistryLoginInput{
		Registry: sp("registry.example.com:5000"), Username: sp("ci"), Password: sp(registryPassword1),
		Scope: sp("projects"), Projects: &[]string{atlas.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	for project, want := range map[string]bool{atlas.ID: true, borg.ID: false, "": false} {
		got, err := o.registryLoginsFor(project)(ctx, "registry.example.com:5000")
		if err != nil || (got != nil) != want {
			t.Errorf("project %q: %v, %v; want a login %v", project, got, err, want)
		}
	}
	if got, err := o.registryLoginsFor(atlas.ID)(ctx, "registry.example.com"); got != nil || err != nil {
		t.Errorf("another port got the login: %v, %v", got, err)
	}

	// Under another key the login cannot be opened, and the lookup says
	// what to do without quoting anything sealed.
	key := make([]byte, 32)
	key[0] = 1
	box, err := secretbox.New(key)
	if err != nil {
		t.Fatal(err)
	}
	o.vault.mu.Lock()
	o.vault.box = box
	o.vault.mu.Unlock()
	_, err = o.registryLoginsFor(atlas.ID)(ctx, "registry.example.com:5000")
	if err == nil || !strings.Contains(err.Error(), "enter its password again") {
		t.Errorf("an unreadable login: %v", err)
	}
	list, err := o.ListRegistryLogins(ctx)
	if err != nil || len(list) != 1 || !list[0].Unreadable || list[0].ID != l.ID {
		t.Errorf("list under another key = %+v, %v", list, err)
	}
	if s := fmt.Sprintf("%v %+v", list, list); strings.Contains(s, registryPassword1) {
		t.Errorf("list prints a password: %s", s)
	}
}
