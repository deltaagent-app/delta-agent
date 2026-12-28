package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
	"time"

	"deltaagent.app/delta-agent/internal/model"
)

func TestUsersAndTheLastAdmin(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)

	if n, admins, err := s.CountUsers(ctx); err != nil || n != 0 || admins != 0 {
		t.Fatalf("empty count = %d, %d, %v", n, admins, err)
	}
	ada, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "ada", DisplayName: "Ada", Role: "admin"}, PasswordHash: "h1"})
	if err != nil {
		t.Fatal(err)
	}
	if ada.ID == "" || !ada.HasPassword || ada.Name() != "Ada" || ada.CreatedAt.IsZero() {
		t.Fatalf("created = %+v", ada)
	}
	if _, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "ada", Role: "viewer"}}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("a second ada: %v", err)
	}
	bob, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "bob", Role: "operator"}})
	if err != nil {
		t.Fatal(err)
	}
	if bob.HasPassword || bob.Name() != "bob" {
		t.Fatalf("bob = %+v", bob)
	}
	if n, admins, _ := s.CountUsers(ctx); n != 2 || admins != 1 {
		t.Fatalf("count = %d, %d", n, admins)
	}

	// The only admin can be neither demoted, disabled nor deleted.
	viewer, yes := "viewer", true
	if _, err := s.UpdateUser(ctx, ada.ID, UserChange{Role: &viewer}); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("demote the last admin: %v", err)
	}
	if _, err := s.UpdateUser(ctx, ada.ID, UserChange{Disabled: &yes}); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("disable the last admin: %v", err)
	}
	if err := s.DeleteUser(ctx, ada.ID); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("delete the last admin: %v", err)
	}
	admin := "admin"
	if _, err := s.UpdateUser(ctx, bob.ID, UserChange{Role: &admin}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.UpdateUser(ctx, ada.ID, UserChange{Role: &viewer}); err != nil || got.Role != "viewer" {
		t.Fatalf("demote ada beside bob: %+v, %v", got, err)
	}
	if got, _ := s.GetUserByUsername(ctx, "ada"); got == nil || got.Role != "viewer" {
		t.Fatalf("by username = %+v", got)
	}
	if _, err := s.GetUserByUsername(ctx, "nobody"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown username: %v", err)
	}
	list, err := s.ListUsers(ctx)
	if err != nil || len(list) != 2 || list[0].Username != "ada" || list[1].Username != "bob" {
		t.Fatalf("list = %+v, %v", list, err)
	}
}

func TestSessionsEndWithPasswordOrDisable(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	now := time.Now().UTC()
	u, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "cy", Role: "operator"}, PasswordHash: "h"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "root", Role: "admin"}}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSession(ctx, u.ID, hh("hash-a"), "Firefox", "password", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSession(ctx, u.ID, hh("hash-b"), "curl", "passkey", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateSession(ctx, u.ID, hh("hash-old"), "", "", now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	got, _, err := s.SessionUser(ctx, hh("hash-a"), now)
	if err != nil || got.ID != u.ID {
		t.Fatalf("session user = %+v, %v", got, err)
	}
	if _, _, err := s.SessionUser(ctx, hh("hash-old"), now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired session: %v", err)
	}
	sessions, hashes, err := s.ListSessions(ctx, u.ID, now)
	if err != nil || len(sessions) != 2 || len(hashes) != 2 || len(sessions[0].ID) != sessionIDLength {
		t.Fatalf("sessions = %+v, %v", sessions, err)
	}
	if n, err := s.PruneSessions(ctx, now); err != nil || n != 1 {
		t.Fatalf("prune = %d, %v", n, err)
	}
	if err := s.DeleteSessionByID(ctx, u.ID, hh("hash-b")[:6]); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a short id must not match: %v", err)
	}
	if err := s.DeleteSessionByID(ctx, u.ID, sessions[1].ID); err != nil {
		t.Fatalf("delete by id: %v", err)
	}
	if left, _, _ := s.ListSessions(ctx, u.ID, now); len(left) != 1 {
		t.Fatalf("sessions after deleting one = %+v", left)
	}

	// A new password ends every session.
	h2 := "h2"
	if _, err := s.UpdateUser(ctx, u.ID, UserChange{PasswordHash: &h2}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SessionUser(ctx, hh("hash-a"), now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("session after a password change: %v", err)
	}

	// So does switching the account off; its tokens stop resolving to an
	// enabled user (the caller checks Disabled) but are kept.
	if err := s.CreateSession(ctx, u.ID, hh("hash-c"), "", "oidc", now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	tok, err := s.CreateUserToken(ctx, model.UserToken{UserID: u.ID, Name: "ci", Prefix: "plu_abcdef"}, "tok-hash")
	if err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := s.UpdateUser(ctx, u.ID, UserChange{Disabled: &yes}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.SessionUser(ctx, hh("hash-c"), now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("session after disable: %v", err)
	}
	owner, gotTok, err := s.TokenUser(ctx, "tok-hash", now)
	if err != nil || owner.DisabledAt == nil || gotTok.ID != tok.ID {
		t.Fatalf("token of a disabled user = %+v, %+v, %v", owner, gotTok, err)
	}
}

func TestUserTokens(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	now := time.Now().UTC()
	u, err := s.CreateUser(ctx, UserRecord{User: model.User{Username: "dee", Role: "operator"}})
	if err != nil {
		t.Fatal(err)
	}
	past := now.Add(-time.Hour)
	if _, err := s.CreateUserToken(ctx, model.UserToken{UserID: u.ID, Name: "old", Prefix: "plu_111111", ExpiresAt: &past}, "h-old"); err != nil {
		t.Fatal(err)
	}
	live, err := s.CreateUserToken(ctx, model.UserToken{UserID: u.ID, Name: "ci", Prefix: "plu_222222"}, "h-live")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.TokenUser(ctx, "h-old", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired token: %v", err)
	}
	if err := s.TouchUserToken(ctx, live.ID, u.ID, now); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListUserTokens(ctx, u.ID)
	if err != nil || len(list) != 2 {
		t.Fatalf("tokens = %+v, %v", list, err)
	}
	if err := s.DeleteUserToken(ctx, "usr_other", live.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoking another user's token: %v", err)
	}
	if err := s.DeleteUserToken(ctx, u.ID, live.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.TokenUser(ctx, "h-live", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked token: %v", err)
	}
	if err := s.DeleteUser(ctx, u.ID); err != nil {
		t.Fatal(err)
	}
	if list, _ := s.ListUserTokens(ctx, u.ID); len(list) != 0 {
		t.Fatalf("a deleted user's tokens remain: %+v", list)
	}
}

func TestEventsCarryTheContextActor(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	if err := s.AppendEvent(ctx, model.TimelineEvent{Type: "server.thing"}); err != nil {
		t.Fatal(err)
	}
	actx := model.WithActor(ctx, model.Actor{ID: "usr_1", Name: "Ada"})
	if err := s.AppendEvent(actx, model.TimelineEvent{Type: "human.thing"}); err != nil {
		t.Fatal(err)
	}
	// An explicit actor wins over the context's.
	if err := s.AppendEvent(actx, model.TimelineEvent{Type: "explicit", ActorID: "usr_2", ActorName: "Bob"}); err != nil {
		t.Fatal(err)
	}
	// WithoutActor drops it for work nobody should be named for.
	if err := s.AppendEvent(model.WithoutActor(actx), model.TimelineEvent{Type: "agent.thing"}); err != nil {
		t.Fatal(err)
	}
	evs, err := s.ListEvents(ctx, "", 0)
	if err != nil || len(evs) != 4 {
		t.Fatalf("events = %+v, %v", evs, err)
	}
	want := [][2]string{{"", ""}, {"usr_1", "Ada"}, {"usr_2", "Bob"}, {"", ""}}
	for i, e := range evs {
		if e.ActorID != want[i][0] || e.ActorName != want[i][1] {
			t.Errorf("event %d (%s) actor = %q %q, want %q %q", i, e.Type, e.ActorID, e.ActorName, want[i][0], want[i][1])
		}
	}
}

// hh is a session token hash for a label, shaped like the real ones.
func hh(label string) string {
	sum := sha256.Sum256([]byte(label))
	return hex.EncodeToString(sum[:])
}

func TestMessagesNameThePersonNotTheAgent(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	if err := s.CreateTask(ctx, model.Task{ID: "tsk_1", Title: "t", Prompt: "p", RepoPath: t.TempDir(), AgentKind: "claude"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateRun(ctx, model.Run{ID: "run_1", TaskID: "tsk_1", Attempt: 1, AgentKind: "claude", Status: model.RunRunning}); err != nil {
		t.Fatal(err)
	}
	actx := model.WithActor(ctx, model.Actor{ID: "usr_1", Name: "Ada"})
	for _, m := range []model.Message{
		{RunID: "run_1", Role: model.RoleUser, Kind: model.KindText, Content: "please also add a test"},
		{RunID: "run_1", Role: model.RoleSystem, Kind: model.KindStatus, Content: "Marked done"},
		{RunID: "run_1", Role: model.RoleAssistant, Kind: model.KindText, Content: "on it"},
		{RunID: "run_1", Role: model.RoleTool, Kind: model.KindToolResult, Content: "{}"},
	} {
		if _, err := s.AppendMessage(actx, m); err != nil {
			t.Fatal(err)
		}
	}
	msgs, _, err := s.ListMessages(ctx, "run_1", 0, 0)
	if err != nil || len(msgs) != 4 {
		t.Fatalf("messages = %+v, %v", msgs, err)
	}
	for i, want := range []string{"Ada", "Ada", "", ""} {
		if msgs[i].ActorName != want || (want != "") != (msgs[i].ActorID == "usr_1") {
			t.Errorf("message %d (%s) actor = %q %q, want %q", i, msgs[i].Role, msgs[i].ActorID, msgs[i].ActorName, want)
		}
	}
}
