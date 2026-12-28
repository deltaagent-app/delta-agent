package main

import (
	"bufio"
	"bytes"
	"context"
	"flag"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
	"deltaagent.app/delta-agent/internal/orchestrator"
	"deltaagent.app/delta-agent/internal/secretbox"
	"deltaagent.app/delta-agent/internal/store"
	"deltaagent.app/delta-agent/internal/userauth"
)

func newUserCLI(t *testing.T, stdin string, terminal bool) (userCLI, *bytes.Buffer) {
	t.Helper()
	t.Cleanup(userauth.SetTestIterations(1000))
	st, err := store.Open(filepath.Join(t.TempDir(), "delta-agent.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var out bytes.Buffer
	return userCLI{st: st, in: bufio.NewReader(strings.NewReader(stdin)), out: &out, terminal: terminal, echo: func(bool) {}}, &out
}

func TestUserCLI(t *testing.T) {
	ctx := context.Background()
	cli, out := newUserCLI(t, "short\n", false)
	if err := cli.run(ctx, "add", []string{"bob"}, "operator", ""); err == nil || !strings.Contains(err.Error(), "first account must be an admin") {
		t.Fatalf("a first operator: %v", err)
	}
	if err := cli.run(ctx, "add", []string{"ada"}, "admin", ""); err == nil {
		t.Fatal("a short password was accepted")
	}

	cli.in = bufio.NewReader(strings.NewReader("ada-password-1\n"))
	if err := cli.run(ctx, "add", []string{"Ada"}, "admin", "Ada L."); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Sign-in is now on") {
		t.Fatalf("output = %q", out.String())
	}
	u, err := cli.st.GetUserByUsername(ctx, "ada")
	if err != nil || u.DisplayName != "Ada L." || u.Role != "admin" || !userauth.VerifyPassword(u.PasswordHash, "ada-password-1") {
		t.Fatalf("ada = %+v, %v", u, err)
	}

	// On a terminal the password is asked twice and must match.
	cli.terminal = true
	cli.in = bufio.NewReader(strings.NewReader("bob-password-1\nbob-password-2\n"))
	if err := cli.run(ctx, "add", []string{"bob"}, "operator", ""); err == nil || !strings.Contains(err.Error(), "differ") {
		t.Fatalf("mismatched passwords: %v", err)
	}
	cli.in = bufio.NewReader(strings.NewReader("bob-password-1\nbob-password-1\n"))
	if err := cli.run(ctx, "add", []string{"bob"}, "operator", ""); err != nil {
		t.Fatal(err)
	}

	// The last admin stays.
	if err := cli.run(ctx, "role", []string{"ada", "viewer"}, "", ""); err == nil || !strings.Contains(err.Error(), "at least one enabled admin") {
		t.Fatalf("demote the last admin: %v", err)
	}
	if err := cli.run(ctx, "disable", []string{"ada"}, "", ""); err == nil {
		t.Fatal("disabled the last admin")
	}
	if err := cli.run(ctx, "role", []string{"bob", "admin"}, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := cli.run(ctx, "disable", []string{"ada"}, "", ""); err != nil {
		t.Fatal(err)
	}
	cli.in = bufio.NewReader(strings.NewReader("ada-password-9\nada-password-9\n"))
	if err := cli.run(ctx, "passwd", []string{"ada"}, "", ""); err != nil {
		t.Fatal(err)
	}
	u, _ = cli.st.GetUserByUsername(ctx, "ada")
	if !u.Disabled() || !userauth.VerifyPassword(u.PasswordHash, "ada-password-9") {
		t.Fatalf("ada after disable and passwd = %+v", u)
	}

	out.Reset()
	if err := cli.run(ctx, "list", nil, "", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "ada") || !strings.Contains(out.String(), "disabled") || !strings.Contains(out.String(), "bob") {
		t.Fatalf("list = %q", out.String())
	}
	if err := cli.run(ctx, "remove", []string{"ada"}, "", ""); err != nil {
		t.Fatal(err)
	}
	if err := cli.run(ctx, "remove", []string{"ada"}, "", ""); err == nil || !strings.Contains(err.Error(), "no account") {
		t.Fatalf("remove twice: %v", err)
	}
	evs, err := cli.st.ListEvents(ctx, "", 0)
	if err != nil || len(evs) < 5 || evs[0].Payload["via"] != "cli" {
		t.Fatalf("events = %+v, %v", evs, err)
	}
}

func TestSplitUserArgs(t *testing.T) {
	fs := flag.NewFlagSet("user", flag.ContinueOnError)
	for _, name := range []string{"role", "name", "config", "projects"} {
		fs.String(name, "", "")
	}
	fs.Bool("all-projects", false, "")
	pos, flags := splitUserArgs(fs, []string{"ada", "--role", "admin", "--name=Ada L.", "--config", "/c.toml"})
	if strings.Join(pos, ",") != "ada" || strings.Join(flags, " ") != "--role admin --name=Ada L. --config /c.toml" {
		t.Fatalf("pos = %q, flags = %q", pos, flags)
	}
	// A switch takes no value, so the name after it stays a name; an empty
	// value stays a value.
	pos, flags = splitUserArgs(fs, []string{"--all-projects", "bob", "operator", "--projects", ""})
	if !slices.Equal(pos, []string{"bob", "operator"}) || !slices.Equal(flags, []string{"--all-projects", "--projects", ""}) {
		t.Fatalf("pos = %q, flags = %q", pos, flags)
	}
}

// add and role limit an account to some projects and give every one back,
// refuse what the API refuses, and record the change as
// the API does.
func TestUserCLIProjects(t *testing.T) {
	ctx := context.Background()
	cli, out := newUserCLI(t, "ada-password-1\n", false)
	if err := cli.run(ctx, "add", []string{"ada"}, "admin", ""); err != nil {
		t.Fatal(err)
	}
	ids := map[string]string{}
	for _, name := range []string{"Atlas", "Pulse", "Twin", "twin"} {
		p, err := cli.st.CreateProject(ctx, model.Project{Name: name, Path: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		ids[name] = p.ID
	}
	// run runs one command with --projects (nil: without it).
	run := func(projects *string, all bool, cmd, role string, args ...string) error {
		out.Reset()
		c := cli
		c.projects, c.allProjects = projects, all
		c.in = bufio.NewReader(strings.NewReader("some-password-1\n"))
		return c.run(ctx, cmd, args, role, "")
	}
	list := func(s string) *string { return &s }
	user := func(name string) model.User {
		t.Helper()
		u, err := cli.st.GetUserByUsername(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		return u.User
	}
	// payload is the newest timeline event's, as JSON reads it back.
	payload := func(typ string) map[string]any {
		t.Helper()
		evs, err := cli.st.ListEvents(ctx, "", 0)
		if err != nil || len(evs) == 0 {
			t.Fatalf("events = %v, %v", evs, err)
		}
		last := evs[0]
		for _, e := range evs {
			if e.ID > last.ID {
				last = e
			}
		}
		if last.Type != typ || last.Payload["via"] != "cli" {
			t.Fatalf("last event = %+v, want %s from the cli", last, typ)
		}
		return last.Payload
	}
	granted := func(u model.User, want ...model.ProjectGrant) {
		t.Helper()
		if u.AllProjects || !slices.Equal(u.Projects, want) {
			t.Fatalf("%s = every project %v, grants %+v; want %+v", u.Username, u.AllProjects, u.Projects, want)
		}
	}
	atlas := func(role string) model.ProjectGrant { return model.ProjectGrant{ProjectID: ids["Atlas"], Role: role} }
	pulse := func(role string) model.ProjectGrant { return model.ProjectGrant{ProjectID: ids["Pulse"], Role: role} }

	// A new account can start limited: by name in any case, or by id.
	if err := run(list("atlas:operator, "+ids["Pulse"]+":viewer"), false, "add", "operator", "bob"); err != nil {
		t.Fatal(err)
	}
	granted(user("bob"), atlas("operator"), pulse("viewer"))
	if !strings.Contains(out.String(), "Projects: Atlas (operator), Pulse (viewer).") {
		t.Fatalf("add said %q", out.String())
	}
	if p := payload("user.created"); p["all_projects"] != false || len(p["projects"].([]any)) != 2 {
		t.Fatalf("user.created = %+v", p)
	}
	// Without the flags an account has every project, as before.
	if err := run(nil, false, "add", "viewer", "cy"); err != nil {
		t.Fatal(err)
	}
	if u := user("cy"); !u.AllProjects {
		t.Fatalf("cy = %+v", u)
	}
	if p := payload("user.created"); p["all_projects"] != nil || p["projects"] != nil {
		t.Fatalf("user.created = %+v", p)
	}

	// Refused, and nothing changes.
	for _, c := range []struct {
		projects string
		all      bool
		cmd      string
		role     string
		args     []string
		want     string
	}{
		{"Atlas:operator", false, "role", "", []string{"cy", "viewer"}, "its own role caps"},
		{"Atlas:admin", false, "role", "", []string{"bob", "operator"}, "viewer or operator"},
		{"Atlas:viewer,atlas:operator", false, "role", "", []string{"bob", "operator"}, "granted twice"},
		{"Nope:viewer", false, "role", "", []string{"bob", "operator"}, `no project matches "Nope"`},
		{"TWIN:viewer", false, "role", "", []string{"bob", "operator"}, "matches 2 projects"},
		{"Atlas", false, "role", "", []string{"bob", "operator"}, "PROJECT:ROLE"},
		{":viewer", false, "role", "", []string{"bob", "operator"}, "PROJECT:ROLE"},
		{"Atlas:viewer,", false, "role", "", []string{"bob", "operator"}, "PROJECT:ROLE"},
		{"Atlas:viewer", false, "role", "", []string{"ada", "admin"}, "an admin reaches every project"},
		{"Atlas:viewer", false, "role", "", []string{"bob", "admin"}, "an admin reaches every project"},
		{"Atlas:viewer", true, "role", "", []string{"bob", "operator"}, "not both"},
		{"Atlas:viewer", false, "disable", "", []string{"bob"}, "go with add or role"},
		{"Atlas:operator", false, "add", "viewer", []string{"dee"}, "its own role caps"},
		{"Atlas:viewer", false, "add", "admin", []string{"dee"}, "an admin reaches every project"},
	} {
		if err := run(&c.projects, c.all, c.cmd, c.role, c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %v --projects %q = %v, want %q", c.cmd, c.args, c.projects, err, c.want)
		}
	}
	granted(user("bob"), atlas("operator"), pulse("viewer"))
	if u := user("cy"); !u.AllProjects {
		t.Fatalf("cy after the refusals = %+v", u)
	}
	if _, err := cli.st.GetUserByUsername(ctx, "dee"); err == nil {
		t.Fatal("a refused add made the account")
	}

	// An account that has every project is limited with the role it has.
	if err := run(list("Pulse:viewer"), false, "role", "", "cy", "viewer"); err != nil {
		t.Fatal(err)
	}
	granted(user("cy"), pulse("viewer"))
	if p := payload("user.changed"); p["all_projects"] != false || len(p["projects"].([]any)) != 1 || p["role"] != nil {
		t.Fatalf("user.changed = %+v", p)
	}
	// The list replaces the one before; "" leaves none.
	if err := run(list("Pulse:operator"), false, "role", "", "bob", "operator"); err != nil {
		t.Fatal(err)
	}
	granted(user("bob"), pulse("operator"))
	if p := payload("user.changed"); p["all_projects"] != nil || len(p["projects"].([]any)) != 1 {
		t.Fatalf("user.changed = %+v", p)
	}
	// A role alone keeps the projects, lowered with the account.
	if err := run(nil, false, "role", "", "bob", "viewer"); err != nil {
		t.Fatal(err)
	}
	granted(user("bob"), pulse("viewer"))
	if p := payload("user.changed"); p["role"] != "viewer" || len(p["projects"].([]any)) != 1 {
		t.Fatalf("user.changed = %+v", p)
	}
	if err := run(list(""), false, "role", "", "bob", "viewer"); err != nil {
		t.Fatal(err)
	}
	granted(user("bob"))
	if !strings.Contains(out.String(), "Projects: none.") {
		t.Fatalf("role said %q", out.String())
	}

	// Every project again, by the flag or by becoming an admin.
	if err := run(nil, true, "role", "", "cy", "viewer"); err != nil {
		t.Fatal(err)
	}
	if u := user("cy"); !u.AllProjects || len(u.Projects) != 0 || !strings.Contains(out.String(), "Projects: all.") {
		t.Fatalf("cy = %+v, said %q", u, out.String())
	}
	if p := payload("user.changed"); p["all_projects"] != true || p["projects"] != nil {
		t.Fatalf("user.changed = %+v", p)
	}
	if err := run(nil, false, "role", "", "bob", "admin"); err != nil {
		t.Fatal(err)
	}
	if u := user("bob"); !u.AllProjects || len(u.Projects) != 0 {
		t.Fatalf("bob as an admin = %+v", u)
	}
	if p := payload("user.changed"); p["all_projects"] != true || p["role"] != "admin" {
		t.Fatalf("user.changed = %+v", p)
	}
}

// With the secrets key locked by admins' passwords alone, the command
// refuses to take the last one away without --force, and the slot stays
// even then.
func TestUserCLIKeepsTheLastPasswordThatOpensTheKey(t *testing.T) {
	ctx := context.Background()
	t.Cleanup(secretbox.SetTestKDFIterations(1000))
	cli, out := newUserCLI(t, "ada-password-1\n", false)
	cli.keyPath = filepath.Join(t.TempDir(), secretbox.KeyFile)
	if err := cli.run(ctx, "add", []string{"ada"}, "admin", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "delta-agent token new") {
		t.Fatalf("no recovery notice before the lock: %q", out.String())
	}
	cli.in = bufio.NewReader(strings.NewReader("carol-password\n"))
	if err := cli.run(ctx, "add", []string{"carol"}, "admin", ""); err != nil {
		t.Fatal(err)
	}
	ada, _ := cli.st.GetUserByUsername(ctx, "ada")
	box, err := secretbox.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := secretbox.LockWithSlot(cli.keyPath, box, secretbox.Slot{ID: ada.ID, Kind: secretbox.SlotPassword, Tag: orchestrator.KeySlotTag(ada.PasswordHash)}, "ada-password-1"); err != nil {
		t.Fatal(err)
	}

	for _, c := range []struct {
		cmd  string
		args []string
	}{
		{"role", []string{"ada", "operator"}},
		{"disable", []string{"ada"}},
		{"remove", []string{"ada"}},
		{"passwd", []string{"ada"}},
	} {
		cli.in = bufio.NewReader(strings.NewReader("ada-password-2\n"))
		if err := cli.run(ctx, c.cmd, c.args, "", ""); err == nil || !strings.Contains(err.Error(), "--force") {
			t.Fatalf("%s: %v", c.cmd, err)
		}
	}
	if u, _ := cli.st.GetUserByUsername(ctx, "ada"); u.Role != "admin" || u.Disabled() || u.PasswordHash != ada.PasswordHash {
		t.Fatalf("ada changed after the refusals: %+v", u)
	}

	cli.force = true
	out.Reset()
	if err := cli.run(ctx, "role", []string{"ada", "operator"}, "", ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "enabled admin again") {
		t.Fatalf("output = %q", out.String())
	}
	if slots, _ := secretbox.ListSlots(cli.keyPath); len(slots) != 1 || slots[0].ID != ada.ID {
		t.Fatalf("slots = %+v", slots)
	}
	// Made an admin again, her slot opens the key again.
	if err := cli.run(ctx, "role", []string{"ada", "admin"}, "", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := secretbox.OpenSlot(cli.keyPath, ada.ID, "ada-password-1"); err != nil {
		t.Fatal(err)
	}
}

// A new password set with the command drops the password's key slot alone;
// losing the admin role drops the passkeys' too, and a passkey counts as a
// way in.
func TestUserCLIAndPasskeySlots(t *testing.T) {
	ctx := context.Background()
	t.Cleanup(secretbox.SetTestKDFIterations(1000))
	cli, out := newUserCLI(t, "ada-password-1\n", false)
	cli.keyPath = filepath.Join(t.TempDir(), secretbox.KeyFile)
	if err := cli.run(ctx, "add", []string{"ada"}, "admin", ""); err != nil {
		t.Fatal(err)
	}
	cli.in = bufio.NewReader(strings.NewReader("carol-password\n"))
	if err := cli.run(ctx, "add", []string{"carol"}, "admin", ""); err != nil {
		t.Fatal(err)
	}
	ada, _ := cli.st.GetUserByUsername(ctx, "ada")
	key, err := cli.st.CreatePasskey(ctx, store.PasskeyRecord{
		Passkey: model.Passkey{Name: "Laptop", RPID: "localhost", CreatedAt: time.Now()},
		UserID:  ada.ID, CredentialID: "Y3JlZA", PublicKey: "a2V5",
	})
	if err != nil {
		t.Fatal(err)
	}
	box, err := secretbox.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if err := secretbox.LockWithSlot(cli.keyPath, box, secretbox.Slot{ID: ada.ID, Kind: secretbox.SlotPassword, Tag: orchestrator.KeySlotTag(ada.PasswordHash)}, "ada-password-1"); err != nil {
		t.Fatal(err)
	}
	prf := strings.Repeat("p", 32)
	if err := secretbox.PutSlot(cli.keyPath, box, secretbox.Slot{ID: ada.ID, Kind: secretbox.SlotPasskey, Tag: key.ID}, prf); err != nil {
		t.Fatal(err)
	}

	// Her passkey still opens the key, so a new password is fine.
	cli.in = bufio.NewReader(strings.NewReader("ada-password-2\n"))
	if err := cli.run(ctx, "passwd", []string{"ada"}, "", ""); err != nil {
		t.Fatal(err)
	}
	if slots, _ := secretbox.ListSlots(cli.keyPath); len(slots) != 1 || slots[0].Kind != secretbox.SlotPasskey {
		t.Fatalf("slots after a new password = %+v", slots)
	}
	if _, err := secretbox.OpenPasskeySlot(cli.keyPath, ada.ID, key.ID, []byte(prf)); err != nil {
		t.Fatal(err)
	}
	if err := cli.run(ctx, "disable", []string{"ada"}, "", ""); err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("disable the holder of the last slot: %v", err)
	}

	carol, _ := cli.st.GetUserByUsername(ctx, "carol")
	if err := secretbox.PutSlot(cli.keyPath, box, secretbox.Slot{ID: carol.ID, Kind: secretbox.SlotPassword, Tag: orchestrator.KeySlotTag(carol.PasswordHash)}, "carol-password"); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := cli.run(ctx, "disable", []string{"ada"}, "", ""); err != nil {
		t.Fatal(err)
	}
	if slots, _ := secretbox.ListSlots(cli.keyPath); len(slots) != 1 || slots[0].ID != carol.ID || !strings.Contains(out.String(), "no longer opens the secrets key") {
		t.Fatalf("slots = %+v, output %q", slots, out.String())
	}
}
