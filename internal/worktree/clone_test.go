package worktree

import (
	"context"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCloneURL(t *testing.T) {
	for _, ok := range []string{
		"https://github.com/owner/repo.git",
		"  https://gitlab.com/group/sub/repo  ",
		"http://git.example.internal/repo",
		"ssh://git@github.com/owner/repo.git",
		"git://example.org/repo.git",
		"git@github.com:owner/repo.git",
		"github.com:owner/repo",
	} {
		if _, err := CloneURL(ok); err != nil {
			t.Errorf("CloneURL(%q) = %v, want accepted", ok, err)
		}
	}
	for _, bad := range []string{
		"",
		"/home/me/repo",
		"./repo",
		"~/repo",
		"file:///home/me/repo",
		"ext::sh -c touch% /tmp/pwned",
		"fd::17",
		"--upload-pack=touch /tmp/x",
		"https://user:token@github.com/owner/repo.git",
		"https://token@github.com/owner/repo.git",
		"ssh://git:secret@host/repo",
		"https://github.com/owner/repo name",
		"ftp://example.org/repo",
		"C:/repo",
		"host::path",
	} {
		if _, err := CloneURL(bad); !errors.Is(err, ErrCloneURL) {
			t.Errorf("CloneURL(%q) = %v, want ErrCloneURL", bad, err)
		}
	}
}

func TestRepoName(t *testing.T) {
	for in, want := range map[string]string{
		"https://github.com/owner/repo.git":  "repo",
		"https://gitlab.com/group/sub/proj/": "proj",
		"git@github.com:owner/my-tool.git":   "my-tool",
		"ssh://git@host:2222/a/b/c.git":      "c",
		"https://example.org/weird%20name":   "weird-name",
		"https://example.org/":               "repository",
		"git@host:.git":                      "repository",
	} {
		if got := RepoName(in); got != want {
			t.Errorf("RepoName(%q) = %q, want %q", in, got, want)
		}
	}
	for name, want := range map[string]bool{
		"repo": true, "my-tool_2.0": true, "": false, ".hidden": false,
		"a/b": false, "..": false, "sp ace": false,
	} {
		if got := ValidFolderName(name); got != want {
			t.Errorf("ValidFolderName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestClone(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	ctx := context.Background()
	origin := filepath.Join(t.TempDir(), "origin")
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", origin},
		{"-C", origin, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "first"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	parent := t.TempDir()
	if err := Clone(ctx, origin, parent, "copy"); err != nil {
		t.Fatalf("Clone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(parent, "copy", ".git")); err != nil {
		t.Fatalf("no .git in the clone: %v", err)
	}

	err := Clone(ctx, filepath.Join(t.TempDir(), "missing"), parent, "broken")
	if !errors.Is(err, ErrClone) {
		t.Fatalf("Clone of a missing repository = %v, want ErrClone", err)
	}
	if !strings.Contains(err.Error(), "does not exist") {
		t.Errorf("error = %q, want it to say the repository does not exist", err)
	}
	if _, err := os.Stat(filepath.Join(parent, "broken")); !os.IsNotExist(err) {
		t.Errorf("a failed clone left its folder behind: %v", err)
	}

	if err := Clone(ctx, origin, parent, "copy"); !errors.Is(err, ErrClone) {
		t.Errorf("Clone into an existing folder = %v, want ErrClone", err)
	}
	if _, err := os.Stat(filepath.Join(parent, "copy", ".git")); err != nil {
		t.Errorf("a refused clone removed the existing folder: %v", err)
	}
}

func TestCloneBranch(t *testing.T) {
	for in, want := range map[string]string{
		"":                "",
		"  main ":         "main",
		"release/2.0":     "release/2.0",
		"feature/x_y-z.1": "feature/x_y-z.1",
	} {
		got, err := CloneBranch(in)
		if err != nil || got != want {
			t.Errorf("CloneBranch(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{
		"-b", "--upload-pack=x", "a b", "a..b", "a~1", "a^", "a:b", "a?", "a*", "a[b",
		"/main", "main/", "a//b", "main.", "x.lock", ".hidden", "a/.b", "a@{1}", "a\\b",
	} {
		if _, err := CloneBranch(bad); !errors.Is(err, ErrCloneURL) {
			t.Errorf("CloneBranch(%q) = %v, want refused", bad, err)
		}
	}
}

func TestHTTPSHost(t *testing.T) {
	for in, want := range map[string]string{
		"https://GitHub.com/o/r.git":         "github.com",
		"https://gitlab.example:8443/g/r":    "gitlab.example:8443",
		"http://github.com/o/r.git":          "",
		"ssh://git@github.com/o/r.git":       "",
		"git@github.com:o/r.git":             "",
		"https:///nohost":                    "",
		" https://bitbucket.org/team/r.git ": "bitbucket.org",
	} {
		if got := HTTPSHost(in); got != want {
			t.Errorf("HTTPSHost(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseCloneProgress(t *testing.T) {
	for line, want := range map[string]CloneProgress{
		"remote: Enumerating objects: 1234, done.":                          {Phase: ClonePreparing, Percent: -1},
		"remote: Counting objects:  45% (556/1234)":                         {Phase: ClonePreparing, Percent: 45},
		"remote: Compressing objects: 100% (500/500), done.":                {Phase: ClonePreparing, Percent: 100},
		"Receiving objects:  45% (556/1234), 1.20 MiB | 2.30 MiB/s":         {Phase: CloneReceiving, Percent: 45, Transfer: "1.20 MiB | 2.30 MiB/s"},
		"Receiving objects: 100% (1234/1234), 5.00 MiB | 3.00 MiB/s, done.": {Phase: CloneReceiving, Percent: 100, Transfer: "5.00 MiB | 3.00 MiB/s"},
		"Receiving objects:   3% (40/1234)":                                 {Phase: CloneReceiving, Percent: 3},
		"Receiving objects: 100% (7/7), done.":                              {Phase: CloneReceiving, Percent: 100},
		"Resolving deltas:  30% (210/700)":                                  {Phase: CloneResolving, Percent: 30},
		"Updating files:  50% (100/200)":                                    {Phase: CloneCheckout, Percent: 50},
		"Filtering content: 100% (3/3), 1.00 KiB | 1.00 KiB/s, done.":       {Phase: CloneCheckout, Percent: 100},
	} {
		got, ok := ParseCloneProgress(line)
		if !ok || got != want {
			t.Errorf("ParseCloneProgress(%q) = %+v, %v; want %+v", line, got, ok, want)
		}
	}
	for _, line := range []string{
		"Cloning into 'repo'...",
		"remote: Total 1234 (delta 700), reused 1000 (delta 600), pack-reused 0",
		"fatal: Remote branch nope not found in upstream origin",
		"remote: Something new: 50% (1/2)",
		"",
	} {
		if got, ok := ParseCloneProgress(line); ok {
			t.Errorf("ParseCloneProgress(%q) = %+v, want no progress", line, got)
		}
	}
}

// gitOrigin makes a repository with a commit on main and one on a second
// branch, and returns its path.
func gitOrigin(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	origin := filepath.Join(t.TempDir(), "origin")
	commit := []string{"-C", origin, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m"}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main", origin},
		append(commit, "first"),
		{"-C", origin, "checkout", "-q", "-b", "release/2"},
		append(commit, "second"),
		{"-C", origin, "checkout", "-q", "main"},
	} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return origin
}

// A clone checks out the branch asked for and reports git's progress; a
// branch the repository lacks is named, and its folder removed.
func TestCloneIntoBranchAndProgress(t *testing.T) {
	origin := gitOrigin(t)
	ctx := context.Background()
	parent := t.TempDir()
	dest, err := PrepareClone(parent, "copy")
	if err != nil {
		t.Fatal(err)
	}
	var phases []string
	// file:// takes the pack protocol a remote would, so git reports
	// progress.
	err = CloneInto(ctx, CloneOptions{
		URL: "file://" + filepath.ToSlash(origin), Dir: dest, Branch: "release/2",
		Progress: func(p CloneProgress) { phases = append(phases, p.Phase) },
	})
	if err != nil {
		t.Fatalf("CloneInto: %v", err)
	}
	out, err := exec.Command("git", "-C", dest, "branch", "--show-current").Output()
	if err != nil || strings.TrimSpace(string(out)) != "release/2" {
		t.Fatalf("checked out %q (%v), want release/2", out, err)
	}
	if !slices.Contains(phases, CloneReceiving) {
		t.Errorf("progress phases = %v, want receiving among them", phases)
	}

	dest, err = PrepareClone(parent, "nobranch")
	if err != nil {
		t.Fatal(err)
	}
	err = CloneInto(ctx, CloneOptions{URL: "file://" + filepath.ToSlash(origin), Dir: dest, Branch: "nope"})
	if !errors.Is(err, ErrClone) || !strings.Contains(err.Error(), "no branch nope") {
		t.Fatalf("clone of a missing branch = %v, want it named", err)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Errorf("a failed clone left its folder behind: %v", err)
	}
}

// A cancelled clone stops git and everything it started, and removes the
// folder.
func TestCloneIntoCancel(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	reached := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case reached <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)

	ctx, cancel := context.WithCancel(context.Background())
	dest, err := PrepareClone(t.TempDir(), "slow")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- CloneInto(ctx, CloneOptions{URL: srv.URL + "/repo.git", Dir: dest}) }()
	select {
	case <-reached:
	case <-time.After(testWaitBound(t)):
		t.Fatal("git never reached the server")
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, ErrCloneCanceled) {
			t.Fatalf("cancelled clone = %v, want ErrCloneCanceled", err)
		}
	case <-time.After(testWaitBound(t)):
		t.Fatal("a cancelled clone did not return")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Errorf("a cancelled clone left its folder behind: %v", err)
	}
}

// A stored token reaches the host it is bound to as Basic auth, through the
// helper, and never another host.
func TestCloneIntoCredential(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	var mu sync.Mutex
	var auths []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Header.Get("Authorization"))
		mu.Unlock()
		if r.Header.Get("Authorization") == "" {
			w.Header().Set("WWW-Authenticate", `Basic realm="git"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		// Signed in, but there is no repository here.
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_SSL_CAINFO", ca)
	// The user's own helpers are reset: one that answered would be used.
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")

	host := HTTPSHost(srv.URL)
	clone := func(bound string) error {
		dest, err := PrepareClone(t.TempDir(), "private")
		if err != nil {
			t.Fatal(err)
		}
		return CloneInto(context.Background(), CloneOptions{
			URL: srv.URL + "/owner/private.git", Dir: dest,
			Credential: &CloneCredential{Host: bound, Username: "x-access-token", Token: "tok-123"},
		})
	}

	err := clone(host)
	if !errors.Is(err, ErrClone) || !strings.Contains(err.Error(), "token") {
		t.Fatalf("clone with a token = %v, want the token named in the failure", err)
	}
	want := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:tok-123"))
	mu.Lock()
	sent := slices.Contains(auths, want)
	auths = nil
	mu.Unlock()
	if !sent {
		t.Fatalf("the bound host never received the token")
	}

	if err := clone("github.com"); !errors.Is(err, ErrClone) {
		t.Fatalf("clone with another host's token = %v, want ErrClone", err)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, a := range auths {
		if a != "" {
			t.Fatalf("a token bound to another host was sent: %q", a)
		}
	}
}

// What git says is the short reason, or marked as git's own words.
func TestCloneErrorMarksGitsOwnWords(t *testing.T) {
	err := cloneError("remote: hello\nfatal: the moon is full\n", "", false)
	var said *GitSaidError
	if !errors.As(err, &said) || said.Line != "the moon is full" || !errors.Is(err, ErrClone) || err.Error() != ErrClone.Error()+": the moon is full" {
		t.Errorf("unknown: %v", err)
	}
	if err := cloneError("fatal: Could not resolve host: git.example.com", "", false); errors.As(err, &said) || !errors.Is(err, ErrClone) {
		t.Errorf("known: %v", err)
	}
}
