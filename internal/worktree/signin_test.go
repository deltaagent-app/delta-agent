//go:build unix

package worktree

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	hungHelper    = `!trap "" TERM; sleep 600; :`
	missingHelper = `!:`
	savedHelper   = `!printf 'username=ci\npassword=s3cret\n'; :`
)

// quickTimeouts makes the calls to a host give up soon.
func quickTimeouts(t *testing.T) {
	t.Helper()
	push, read, cli, wait := pushTimeout, pushReadTimeout, cliTimeout, signInWait
	pushTimeout, pushReadTimeout, cliTimeout, signInWait = 3*time.Second, 3*time.Second, 2*time.Second, 2*time.Second
	t.Cleanup(func() { pushTimeout, pushReadTimeout, cliTimeout, signInWait = push, read, cli, wait })
}

// signInHost is a Git host that wants a sign-in and accepts none.
func signInHost(t *testing.T) string {
	t.Helper()
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	t.Cleanup(host.Close)
	return host.URL
}

// ownHelper leaves a repository with exactly this credential helper.
func ownHelper(t *testing.T, repo, helper string) {
	t.Helper()
	runGit(t, repo, "config", "--replace-all", "credential.helper", "")
	runGit(t, repo, "config", "--add", "credential.helper", helper)
}

func wantNoAnswer(t *testing.T, err error, host string) {
	t.Helper()
	if !errors.Is(err, ErrSignInNoAnswer) || !strings.Contains(err.Error(), host) || !strings.Contains(err.Error(), "unlock the keyring") {
		t.Fatalf("got %v, want no answer from the sign-in to %s", err, host)
	}
	if strings.Contains(err.Error(), "s3cret") {
		t.Fatalf("a secret is in %v", err)
	}
}

// The sign-in is asked within a bound, and hung, missing and saved ones differ.
func TestSignInAnswers(t *testing.T) {
	quickTimeouts(t)
	repo := newTestRepo(t)
	runGit(t, repo, "remote", "add", "origin", "https://git.example.test/acme/shop.git")
	hosts := ReadRemoteHosts(t.Context(), []string{repo, filepath.Join(repo, "gone"), repo})
	if len(hosts.SignIns) != 1 || hosts.SignIns[0].Host != "git.example.test" {
		t.Fatalf("hosts %+v", hosts)
	}
	for _, c := range []struct {
		helper string
		want   SignInAnswer
	}{
		{hungHelper, SignInHung}, {missingHelper, SignInMissing}, {savedHelper, SignInAnswered},
	} {
		ownHelper(t, repo, c.helper)
		start := time.Now()
		if got := hosts.SignIns[0].Ask(t.Context()); got != c.want {
			t.Errorf("%s: %s, want %s", c.helper, got, c.want)
		}
		if took := time.Since(start); took > 30*time.Second {
			t.Errorf("%s: it took %s", c.helper, took)
		}
	}
	ownHelper(t, repo, hungHelper)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := hosts.SignIns[0].Ask(ctx); got != SignInUnknown {
		t.Errorf("a caller that gave up got %s", got)
	}
}

func TestReadRemoteHosts(t *testing.T) {
	repo := newTestRepo(t)
	for name, address := range map[string]string{
		"a": "git@github.com:acme/shop.git", "b": "https://gitlab.example.test:8443/acme/shop.git",
		"c": "https://ci:s3cret@git.example.test/acme/shop.git", "d": t.TempDir(),
	} {
		runGit(t, repo, "remote", "add", name, address)
	}
	got := ReadRemoteHosts(t.Context(), []string{repo})
	if len(got.SignIns) != 1 || got.SignIns[0].Host != "gitlab.example.test:8443" {
		t.Errorf("sign-ins %+v", got.SignIns)
	}
	if gh, gl := got.Providers[ProviderGitHub], got.Providers[ProviderGitLab]; len(gh) != 1 || gh[0] != "github.com" ||
		len(gl) != 1 || gl[0] != "gitlab.example.test" {
		t.Errorf("providers %+v", got.Providers)
	}
}

// A push and a read say that the sign-in hangs, that it was refused, and work
// their way back to the host's own answer once the helper answers.
func TestGitCallsTellAHungSignInFromARefusedOne(t *testing.T) {
	quickTimeouts(t)
	repo := newTestRepo(t)
	address := signInHost(t) + "/acme/shop.git"
	runGit(t, repo, "remote", "add", "origin", address)
	runGit(t, repo, "branch", "work")
	dest, err := requestDestination(t.Context(), repo, "work", "")
	if err != nil {
		t.Fatal(err)
	}
	push := func() error { return pushRequest(t.Context(), repo, dest, "work", "") }
	read := func() error { _, _, err := hostRefs(t.Context(), repo, dest, "work", ""); return err }

	ownHelper(t, repo, hungHelper)
	wantNoAnswer(t, push(), "127.0.0.1")
	wantNoAnswer(t, read(), "127.0.0.1")
	for _, helper := range []string{savedHelper, missingHelper} {
		ownHelper(t, repo, helper)
		if err := push(); !errors.Is(err, ErrPushFailed) || errors.Is(err, ErrSignInNoAnswer) || !strings.Contains(err.Error(), "refused access") {
			t.Errorf("push with %s: %v", helper, err)
		}
		if err := read(); !errors.Is(err, ErrRemoteUnread) || errors.Is(err, ErrSignInNoAnswer) || !strings.Contains(err.Error(), "refused access") {
			t.Errorf("read with %s: %v", helper, err)
		}
	}
}

// A slow host is not a sign-in that hangs.
func TestASlowHostIsNotAHungSignIn(t *testing.T) {
	quickTimeouts(t)
	repo := newTestRepo(t)
	stop := make(chan struct{})
	host := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	}))
	defer host.Close()
	defer close(stop)
	ownHelper(t, repo, savedHelper)
	runGit(t, repo, "remote", "add", "origin", host.URL+"/acme/shop.git")
	runGit(t, repo, "branch", "work")
	dest, err := requestDestination(t.Context(), repo, "work", "")
	if err != nil {
		t.Fatal(err)
	}
	err = pushRequest(t.Context(), repo, dest, "work", "")
	if !errors.Is(err, ErrPushFailed) || errors.Is(err, ErrSignInNoAnswer) || !strings.Contains(err.Error(), "127.0.0.1 took too long") {
		t.Fatalf("got %v", err)
	}
}

// glab whose keyring hangs: when the request is opened, only once the branch
// is pushed, and when a status is read. Signed out keeps its own error.
func TestAHungCLISignIn(t *testing.T) {
	quickTimeouts(t)
	repo := newTestRepo(t)
	bare := filepath.Join(t.TempDir(), "origin.git")
	runGit(t, repo, "init", "-q", "--bare", bare)
	runGit(t, repo, "remote", "add", "origin", "https://gitlab.example.test/acme/shop.git")
	runGit(t, repo, "remote", "set-url", "--push", "origin", bare)
	runGit(t, repo, "branch", "work")
	bin := t.TempDir()
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	glab := func(script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, "glab"), []byte("#!/bin/sh\n"+script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	open := func() error {
		_, err := (&Manager{Root: t.TempDir()}).OpenPullRequest(t.Context(), PullRequestInput{
			Repo: repo, Branch: "work", BaseBranch: "main", Title: "Work", Provider: ProviderGitLab,
		})
		return err
	}
	const requestURL = "https://gitlab.example.test/acme/shop/-/merge_requests/1"
	status := func() error { _, err := RequestStatus(t.Context(), requestURL, repo); return err }

	glab("trap '' TERM\nsleep 600\n")
	wantNoAnswer(t, open(), "gitlab.example.test")
	err := status()
	wantNoAnswer(t, err, "gitlab.example.test")
	if code := RequestStatusCode(err); code != "sign_in_no_answer" {
		t.Errorf("code %q", code)
	}

	asked := filepath.Join(t.TempDir(), "asked")
	glab("if [ \"$1\" = auth ] && [ ! -e '" + asked + "' ]; then touch '" + asked + "'; exit 0; fi\nsleep 600\n")
	err = open()
	wantNoAnswer(t, err, "gitlab.example.test")
	if !strings.Contains(err.Error(), "already pushed") {
		t.Errorf("it does not say that the branch is pushed: %v", err)
	}

	// Signed in, and only the host is slow.
	glab("[ \"$1\" = auth ] && exit 0\nsleep 600\n")
	if err := open(); !errors.Is(err, ErrPRFailed) || errors.Is(err, ErrSignInNoAnswer) {
		t.Errorf("a slow create: %v", err)
	}
	if err := status(); !errors.Is(err, ErrRequestStatus) || errors.Is(err, ErrSignInNoAnswer) {
		t.Errorf("a slow status: %v", err)
	}

	glab("echo 'not logged in' >&2\nexit 1\n")
	if err := open(); !errors.Is(err, ErrGLabAuth) || errors.Is(err, ErrSignInNoAnswer) {
		t.Errorf("signed out: %v", err)
	}
	if err := status(); !errors.Is(err, ErrGLabAuth) || errors.Is(err, ErrSignInNoAnswer) {
		t.Errorf("a status signed out: %v", err)
	}

	glab("[ \"$1\" = auth ] && exit 0\necho " + requestURL + "\n")
	if err := open(); err != nil {
		t.Errorf("once it answers again: %v", err)
	}
}
