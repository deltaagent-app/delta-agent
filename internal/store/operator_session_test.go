package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func addOperatorSession(t *testing.T, s *Store, hash, kind, sha string, lifetime time.Duration) {
	t.Helper()
	if err := s.CreateOperatorSession(context.Background(), OperatorSessionRecord{
		TokenHash: hash, Kind: kind, OperatorSHA256: sha, SealedToken: "sealed-" + hash, UserAgent: "test",
		ExpiresAt: time.Now().UTC().Add(lifetime),
	}); err != nil {
		t.Fatal(err)
	}
}

func TestOperatorSessionLookup(t *testing.T) {
	s, ctx, now := newTestStore(t), context.Background(), time.Now().UTC()
	addOperatorSession(t, s, "cookie", OperatorSessionCookie, "sha-a", time.Hour)
	addOperatorSession(t, s, "old", OperatorSessionCookie, "sha-a", -time.Minute)
	addOperatorSession(t, s, "link", OperatorLink, "sha-a", time.Hour)

	r, err := s.OperatorSession(ctx, "cookie", "sha-a", now)
	if err != nil || r.SealedToken != "sealed-cookie" || r.UserAgent != "test" || r.Kind != OperatorSessionCookie {
		t.Fatalf("session = %+v, %v", r, err)
	}
	for _, tc := range []struct{ name, hash, sha string }{
		{"expired", "old", "sha-a"},
		{"a link is no session", "link", "sha-a"},
		{"another operator token's", "cookie", "sha-b"},
		{"unknown", "nope", "sha-a"},
	} {
		if _, err := s.OperatorSession(ctx, tc.hash, tc.sha, now); !errors.Is(err, ErrNotFound) {
			t.Errorf("%s: err = %v, want ErrNotFound", tc.name, err)
		}
	}
	if err := s.DeleteOperatorSession(ctx, "cookie"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OperatorSession(ctx, "cookie", "sha-a", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a deleted session still resolves: %v", err)
	}
}

func TestOperatorLinkWorksOnce(t *testing.T) {
	s, ctx, now := newTestStore(t), context.Background(), time.Now().UTC()
	addOperatorSession(t, s, "link", OperatorLink, "sha-a", time.Hour)
	addOperatorSession(t, s, "late", OperatorLink, "sha-a", time.Millisecond)

	if _, _, err := s.TakeOperatorLink(ctx, "link", "sha-b", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a link of another token was taken: %v", err)
	}
	if _, _, err := s.TakeOperatorLink(ctx, "late", "sha-a", now.Add(time.Second)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an expired link was taken: %v", err)
	}
	r, unseen, err := s.TakeOperatorLink(ctx, "link", "sha-a", now)
	if err != nil || r.Kind != OperatorLink || unseen {
		t.Fatalf("take = %+v, unseen %v, %v", r, unseen, err)
	}
	if _, _, err := s.TakeOperatorLink(ctx, "link", "sha-a", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a link was taken twice: %v", err)
	}
}

// The first link says nobody has the token, also once it expired and others
// were made, until somebody signs in.
func TestOperatorTokenUnseen(t *testing.T) {
	s, ctx, now := newTestStore(t), context.Background(), time.Now().UTC()
	unseen := func(sha string) bool {
		t.Helper()
		v, err := s.OperatorTokenUnseen(ctx, sha)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if unseen("sha-a") {
		t.Fatal("a token with no first link counts as unseen")
	}
	addOperatorSession(t, s, "first", OperatorFirstLink, "sha-a", -time.Hour)
	addOperatorSession(t, s, "link", OperatorLink, "sha-a", time.Hour)
	if !unseen("sha-a") || unseen("sha-b") {
		t.Fatal("an expired, unused first link must still mark its own token unseen")
	}
	if _, was, err := s.TakeOperatorLink(ctx, "link", "sha-a", now); err != nil || !was {
		t.Fatalf("take a link beside the first one: unseen %v, %v", was, err)
	}
	if unseen("sha-a") {
		t.Fatal("the token still counts as unseen after a sign-in")
	}

	addOperatorSession(t, s, "other", OperatorSessionCookie, "sha-b", time.Hour)
	addOperatorSession(t, s, "kept", OperatorSessionCookie, "sha-a", time.Hour)
	if err := s.DeleteOperatorSessions(ctx, "sha-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OperatorSession(ctx, "other", "sha-b", now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another token's session survived: %v", err)
	}
	if _, err := s.OperatorSession(ctx, "kept", "sha-a", now); err != nil {
		t.Fatalf("this token's session was removed: %v", err)
	}
}
