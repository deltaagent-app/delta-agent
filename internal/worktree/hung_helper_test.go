//go:build unix

package worktree

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// A Git host that asks for a sign-in, and a credential helper that never
// answers: a locked keyring does this to glab.
func TestAHungCredentialHelperEndsWithItsCall(t *testing.T) {
	repo := newTestRepo(t)
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer host.Close()
	asked := filepath.Join(t.TempDir(), "asked")
	runGit(t, repo, "config", "credential.helper", `!trap "" TERM; touch '`+asked+`'; sleep 600; :`)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := gitEnv(ctx, repo, []string{"GIT_TERMINAL_PROMPT=0"}, "ls-remote", host.URL+"/acme/shop.git")
		done <- err
	}()
	for bound := time.Now().Add(testWaitBound(t)); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(asked); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("git ended before it asked the helper: %v", err)
		default:
		}
		if time.Now().After(bound) {
			t.Fatal("git never asked the helper")
		}
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a call that was cut off succeeded")
		}
	case <-time.After(min(time.Minute, testWaitBound(t))):
		t.Fatal("the call waits for the helper")
	}
}
